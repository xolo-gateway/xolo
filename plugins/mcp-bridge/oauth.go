package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"github.com/pkg/errors"
	"golang.org/x/oauth2"

	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
)

// Authentication modes of a node.
const (
	// AuthModeStatic sends a fixed header, the same for every user.
	AuthModeStatic = "static"
	// AuthModeOAuth makes each user authorize Xolo once on the MCP server's
	// authorization server; calls then carry the user's own token.
	AuthModeOAuth = "oauth"
)

// connectToolName is the tool offered while the user has not authorized
// the MCP server yet: calling it gives the link to do so.
const connectToolName = "mcp_bridge_connect"

// oauthSecretKey is the secret holding the token of a user for a node and one
// endpoint. The endpoint is part of the key because it can depend on the
// request ({{header:X-Xolo-Project}}, say): one key per user and node would make
// each destination overwrite the authorization of the previous one, and the user
// authorize again every time they switch.
//
// The endpoint is hashed: it is an URL of arbitrary length, and the key only has
// to tell destinations apart.
func oauthSecretKey(userID, endpoint string) string {
	sum := sha256.Sum256([]byte(endpoint))
	return "oauth:" + userID + ":" + hex.EncodeToString(sum[:16])
}

// legacyOAuthSecretKey is where a token was stored before the key named its
// endpoint. It is read only to move the token to its current key.
func legacyOAuthSecretKey(userID string) string {
	return "oauth:" + userID
}

// oauthEndpointKey is the secret holding the endpoint a user may authorize
// for a node. The plugin writes it when it hands the user the connect link,
// from the node's configuration: the connect page reads the endpoint there,
// never from the request, so a link cannot make Xolo reach another server.
func oauthEndpointKey(userID string) string {
	return "oauth-endpoint:" + userID
}

// oauthToken is the authorization of a user on an MCP server, stored as a
// node secret. It is bound to the endpoint it was obtained for: a token is
// never sent to another server.
type oauthToken struct {
	Endpoint     string           `json:"endpoint"`
	TokenURL     string           `json:"token_url"`
	ClientID     string           `json:"client_id"`
	ClientSecret string           `json:"client_secret,omitempty"`
	AuthStyle    oauth2.AuthStyle `json:"auth_style"`
	AccessToken  string           `json:"access_token"`
	RefreshToken string           `json:"refresh_token,omitempty"`
	Expiry       time.Time        `json:"expiry"`
}

func (t *oauthToken) config() *oauth2.Config {
	return &oauth2.Config{
		ClientID:     t.ClientID,
		ClientSecret: t.ClientSecret,
		Endpoint:     oauth2.Endpoint{TokenURL: t.TokenURL, AuthStyle: t.AuthStyle},
	}
}

// oauthClient holds the authorizations in progress and serializes the
// refreshes: a refresh token rotates, and replaying the former one makes
// the authorization server revoke the whole authorization.
type oauthClient struct {
	http *http.Client
	// host returns the host client and plugin name of a UI request.
	host func(ctx context.Context) (pluginsdk.HostClient, string)

	mu      sync.Mutex
	pending map[string]*pendingAuthorization
	// locks serializes the reads and refreshes of one token. An entry lives
	// only while a caller holds or waits for it: its key carries the endpoint
	// resolved from the request, so a map that kept every key would grow with
	// each value a client sends.
	locks map[[4]string]*keyLock
}

// keyLock is the lock of one token key and the number of callers holding or
// waiting for it.
type keyLock struct {
	mu      sync.Mutex
	holders int
}

func newOAuthClient() *oauthClient {
	return &oauthClient{
		http: &http.Client{Timeout: 30 * time.Second},
		host: func(ctx context.Context) (pluginsdk.HostClient, string) {
			return pluginsdk.HostClientFromContext(ctx), pluginsdk.PluginNameFromContext(ctx)
		},
		pending: map[string]*pendingAuthorization{},
		locks:   map[[4]string]*keyLock{},
	}
}

// pendingAuthorization is an authorization request waiting for the user to
// come back from the authorization server.
type pendingAuthorization struct {
	userID   string
	nodeID   string
	verifier string
	token    oauthToken
	config   *oauth2.Config
	resource string
	created  time.Time
}

// pendingTTL bounds how long the user may take to authorize.
const pendingTTL = 15 * time.Minute

// lock takes the lock of key and returns its release, which drops the entry
// once no caller holds or waits for it.
func (c *oauthClient) lock(key [4]string) (unlock func()) {
	c.mu.Lock()
	l, ok := c.locks[key]
	if !ok {
		l = &keyLock{}
		c.locks[key] = l
	}
	l.holders++
	c.mu.Unlock()

	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		c.mu.Lock()
		defer c.mu.Unlock()
		l.holders--
		if l.holders == 0 {
			delete(c.locks, key)
		}
	}
}

func randomString(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", errors.WithStack(err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// discover finds the authorization server of an MCP endpoint (RFC 9728 then
// RFC 8414).
func (c *oauthClient) discover(ctx context.Context, endpoint string) (*oauthex.AuthServerMeta, string, error) {
	metadataURL := ""

	// An unauthenticated request tells where the resource metadata lives.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(`{}`))
	if err != nil {
		return nil, "", errors.WithStack(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if res, err := c.http.Do(req); err == nil {
		// The body is only drained so the connection can be reused: nothing
		// reads its content, so a read error is irrelevant here.
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<16))
		res.Body.Close()
		if challenges, err := oauthex.ParseWWWAuthenticate(res.Header.Values("WWW-Authenticate")); err == nil {
			for _, ch := range challenges {
				if v := ch.Params["resource_metadata"]; v != "" {
					metadataURL = v
				}
			}
		}
	}
	if metadataURL == "" {
		u, err := url.Parse(endpoint)
		if err != nil {
			return nil, "", errors.WithStack(err)
		}
		metadataURL = u.Scheme + "://" + u.Host + "/.well-known/oauth-protected-resource" + strings.TrimSuffix(u.Path, "/")
	}

	prm, err := oauthex.GetProtectedResourceMetadata(ctx, metadataURL, endpoint, c.http)
	if err != nil {
		return nil, "", errors.Wrap(err, "could not read the protected resource metadata")
	}
	if len(prm.AuthorizationServers) == 0 {
		return nil, "", errors.New("the MCP server names no authorization server")
	}
	issuer := prm.AuthorizationServers[0]
	asm, err := oauthex.GetAuthServerMeta(ctx, strings.TrimSuffix(issuer, "/")+"/.well-known/oauth-authorization-server", issuer, c.http)
	if err != nil || asm == nil {
		return nil, "", errors.New("could not read the authorization server metadata")
	}
	return asm, prm.Resource, nil
}

// start registers Xolo as a client of the authorization server and returns
// the URL the user must open to authorize.
func (c *oauthClient) start(ctx context.Context, userID, nodeID, endpoint, redirectURI string) (string, error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(nodeID) == "" {
		return "", errors.WithStack(ErrNotAuthorized)
	}
	asm, resource, err := c.discover(ctx, endpoint)
	if err != nil {
		return "", err
	}
	if asm.RegistrationEndpoint == "" {
		return "", errors.New("the authorization server does not support dynamic client registration")
	}
	registered, err := oauthex.RegisterClient(ctx, asm.RegistrationEndpoint, &oauthex.ClientRegistrationMetadata{
		ClientName:              "Xolo",
		RedirectURIs:            []string{redirectURI},
		TokenEndpointAuthMethod: "none",
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
	}, c.http)
	if err != nil {
		return "", errors.Wrap(err, "could not register with the authorization server")
	}

	state, err := randomString(24)
	if err != nil {
		return "", err
	}
	verifier := oauth2.GenerateVerifier()
	config := &oauth2.Config{
		ClientID:     registered.ClientID,
		ClientSecret: registered.ClientSecret,
		RedirectURL:  redirectURI,
		Scopes:       asm.ScopesSupported,
		Endpoint:     oauth2.Endpoint{AuthURL: asm.AuthorizationEndpoint, TokenURL: asm.TokenEndpoint, AuthStyle: oauth2.AuthStyleInParams},
	}

	c.mu.Lock()
	for key, p := range c.pending {
		if time.Since(p.created) > pendingTTL {
			delete(c.pending, key)
		}
	}
	c.pending[state] = &pendingAuthorization{
		userID: userID, nodeID: nodeID, verifier: verifier, config: config, resource: resource, created: time.Now(),
		token: oauthToken{Endpoint: endpoint, TokenURL: asm.TokenEndpoint, ClientID: registered.ClientID, ClientSecret: registered.ClientSecret, AuthStyle: oauth2.AuthStyleInParams},
	}
	c.mu.Unlock()

	return config.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oauth2.SetAuthURLParam("resource", resource)), nil
}

// ErrUnknownAuthorization reports a callback matching no request of the
// user: expired, replayed or forged.
var ErrUnknownAuthorization = errors.New("unknown or expired authorization request")

// complete exchanges the code of a callback and stores the token of the
// user. The callback must come from the user who started the request.
func (c *oauthClient) complete(ctx context.Context, host pluginsdk.HostClient, pluginName, userID, state, code string) (*pendingAuthorization, error) {
	c.mu.Lock()
	pending, ok := c.pending[state]
	if ok {
		delete(c.pending, state)
	}
	c.mu.Unlock()
	if !ok || pending.userID != userID || time.Since(pending.created) > pendingTTL {
		return nil, errors.WithStack(ErrUnknownAuthorization)
	}

	token, err := pending.config.Exchange(ctx, code, oauth2.VerifierOption(pending.verifier), oauth2.SetAuthURLParam("resource", pending.resource))
	if err != nil {
		return nil, errors.Wrap(err, "could not exchange the authorization code")
	}
	stored := pending.token
	stored.AccessToken, stored.RefreshToken, stored.Expiry = token.AccessToken, token.RefreshToken, token.Expiry
	if err := saveToken(ctx, host, pluginName, pending.nodeID, userID, &stored); err != nil {
		return nil, err
	}
	c.discardUsedOffer(ctx, host, pluginName, pending.nodeID, userID, stored.Endpoint, pending.created)
	return pending, nil
}

// discardUsedOffer deletes the connect offer the authorization started at
// started was built from, once its endpoint is authorized: a later link must
// come from a new tool call, with the node's configuration of that time. It
// runs under the offer's lock, like offerConnect, and keeps an offer a tool
// call wrote since the authorization started, whatever endpoint it names: its
// link was already handed to the user.
func (c *oauthClient) discardUsedOffer(ctx context.Context, host pluginsdk.HostClient, pluginName, nodeID, userID, endpoint string, started time.Time) {
	unlock := c.lock(offerLock(pluginName, nodeID, userID))
	defer unlock()
	offer, err := readOffer(ctx, host, pluginName, nodeID, userID)
	if err != nil {
		slog.WarnContext(ctx, "mcp-bridge: could not read the connect offer", slog.Any("error", err))
		return
	}
	if offer == nil || offer.Endpoint != endpoint || offer.OfferedAt.After(started) {
		return
	}
	if err := host.DeleteSecret(ctx, "~:"+userID, pluginName, nodeID, oauthEndpointKey(userID)); err != nil {
		slog.WarnContext(ctx, "mcp-bridge: could not discard the connect offer", slog.Any("error", err))
	}
}

func saveToken(ctx context.Context, host pluginsdk.HostClient, pluginName, nodeID, userID string, token *oauthToken) error {
	data, err := json.Marshal(token)
	if err != nil {
		return errors.WithStack(err)
	}
	return errors.WithStack(host.SetSecret(ctx, "~:"+userID, pluginName, nodeID, oauthSecretKey(userID, token.Endpoint), string(data)))
}

// ErrNotAuthorized reports a user who has not authorized the MCP server
// yet, or whose authorization was revoked.
var ErrNotAuthorized = errors.New("the user has not authorized this MCP server")

// accessToken returns a valid access token of the user for the endpoint,
// refreshing and storing it when it expired.
func (c *oauthClient) accessToken(ctx context.Context, host pluginsdk.HostClient, pluginName, nodeID, userID, endpoint string) (string, error) {
	if strings.TrimSpace(userID) == "" {
		return "", errors.WithStack(ErrNotAuthorized)
	}
	unlock := c.lock([4]string{"~:" + userID, pluginName, nodeID, oauthSecretKey(userID, endpoint)})
	defer unlock()

	raw, found, err := host.GetSecret(ctx, "~:"+userID, pluginName, nodeID, oauthSecretKey(userID, endpoint))
	if err != nil {
		return "", errors.WithStack(err)
	}
	if !found {
		if raw, found, err = migrateLegacyToken(ctx, host, pluginName, nodeID, userID, endpoint); err != nil {
			return "", err
		}
	}
	if !found {
		return "", errors.WithStack(ErrNotAuthorized)
	}
	var token oauthToken
	if err := json.Unmarshal([]byte(raw), &token); err != nil || token.Endpoint != endpoint {
		// Obtained for another server: never sent here.
		return "", errors.WithStack(ErrNotAuthorized)
	}

	current := &oauth2.Token{AccessToken: token.AccessToken, RefreshToken: token.RefreshToken, Expiry: token.Expiry}
	if current.Valid() {
		return token.AccessToken, nil
	}
	if token.RefreshToken == "" {
		return "", errors.WithStack(ErrNotAuthorized)
	}

	refreshed, err := token.config().TokenSource(context.WithValue(ctx, oauth2.HTTPClient, c.http), current).Token()
	if err != nil {
		// Refused (revoked, expired): the user must authorize again.
		return "", errors.Wrap(ErrNotAuthorized, err.Error())
	}
	token.AccessToken, token.Expiry = refreshed.AccessToken, refreshed.Expiry
	if refreshed.RefreshToken != "" {
		token.RefreshToken = refreshed.RefreshToken
	}
	if err := saveToken(ctx, host, pluginName, nodeID, userID, &token); err != nil {
		return "", err
	}
	return token.AccessToken, nil
}

// migrateLegacyToken moves a token stored under the key of a previous version
// to the key of its endpoint, so the users who authorized a server before the
// upgrade do not have to authorize it again. Only a token obtained for this
// endpoint is moved: one for another server stays where it is, unused.
//
// The caller holds the lock of the current key; two endpoints migrating at once
// cannot both take the legacy token, since only one of them matches it.
func migrateLegacyToken(ctx context.Context, host pluginsdk.HostClient, pluginName, nodeID, userID, endpoint string) (string, bool, error) {
	raw, found, err := host.GetSecret(ctx, "~:"+userID, pluginName, nodeID, legacyOAuthSecretKey(userID))
	if err != nil {
		return "", false, errors.WithStack(err)
	}
	if !found {
		return "", false, nil
	}
	var token oauthToken
	if err := json.Unmarshal([]byte(raw), &token); err != nil || token.Endpoint != endpoint {
		return "", false, nil
	}
	if err := saveToken(ctx, host, pluginName, nodeID, userID, &token); err != nil {
		return "", false, err
	}
	// The token is already readable under its new key: a failed deletion only
	// leaves a copy nothing reads once moved.
	_ = host.DeleteSecret(ctx, "~:"+userID, pluginName, nodeID, legacyOAuthSecretKey(userID))
	return raw, true, nil
}

// connectURL is the page where a user authorizes the MCP server of a node.
// It names the node only: the endpoint is resolved server-side by
// connectEndpoint.
func connectURL(cfg Config, nodeID string) string {
	return strings.TrimSuffix(cfg.PublicBaseURL, "/") + "/profile/plugins/mcp-bridge/ui/connect?" + url.Values{
		"nodeId": {nodeID},
	}.Encode()
}

// connectOfferTTL bounds how long a connect link stays usable: the endpoint
// it recorded may no longer be the node's once the configuration changes.
const connectOfferTTL = time.Hour

// connectOffer is the endpoint a user was asked to authorize for a node,
// stored under oauthEndpointKey.
type connectOffer struct {
	Endpoint  string    `json:"endpoint"`
	OfferedAt time.Time `json:"offered_at"`
}

// ErrConnectUnavailable reports a connect link that cannot be offered: no
// host, no user or no node to record it for.
var ErrConnectUnavailable = errors.New("no authorization link can be offered")

// offerLock is the lock key of the connect offer of the user for the node:
// offerConnect, connectEndpoint and discardUsedOffer read and change the offer
// under it, so an offer being discarded never deletes a fresh one written
// meanwhile.
func offerLock(pluginName, nodeID, userID string) [4]string {
	return [4]string{"~:" + userID, pluginName, nodeID, oauthEndpointKey(userID)}
}

// offerConnect records the endpoint of the node the user is asked to
// authorize, and returns the link to do so. An offer of the same endpoint
// still fresh is kept as is.
func (c *oauthClient) offerConnect(ctx context.Context, host pluginsdk.HostClient, pluginName, nodeID, userID string, cfg Config) (string, error) {
	if host == nil || strings.TrimSpace(userID) == "" || strings.TrimSpace(nodeID) == "" {
		return "", errors.WithStack(ErrConnectUnavailable)
	}
	key := oauthEndpointKey(userID)
	unlock := c.lock(offerLock(pluginName, nodeID, userID))
	defer unlock()
	if offer, err := readOffer(ctx, host, pluginName, nodeID, userID); err == nil && offer != nil &&
		offer.Endpoint == cfg.Endpoint && time.Since(offer.OfferedAt) < connectOfferTTL/2 {
		return connectURL(cfg, nodeID), nil
	}
	data, err := json.Marshal(connectOffer{Endpoint: cfg.Endpoint, OfferedAt: time.Now()})
	if err != nil {
		return "", errors.WithStack(err)
	}
	if err := host.SetSecret(ctx, "~:"+userID, pluginName, nodeID, key, string(data)); err != nil {
		return "", errors.WithStack(err)
	}
	return connectURL(cfg, nodeID), nil
}

// readOffer returns the offer recorded for the user and the node, nil when
// there is none or it cannot be read.
func readOffer(ctx context.Context, host pluginsdk.HostClient, pluginName, nodeID, userID string) (*connectOffer, error) {
	raw, found, err := host.GetSecret(ctx, "~:"+userID, pluginName, nodeID, oauthEndpointKey(userID))
	if err != nil {
		return nil, errors.WithStack(err)
	}
	if !found {
		return nil, nil
	}
	var offer connectOffer
	if err := json.Unmarshal([]byte(raw), &offer); err != nil {
		return nil, nil
	}
	return &offer, nil
}

// ErrUnknownConnect reports a connect link naming a node the plugin never
// asked the user to authorize, or an offer that expired or was used.
var ErrUnknownConnect = errors.New("no authorization was offered for this node")

// connectEndpoint returns the endpoint recorded by offerConnect for the user
// and the node, as configured, and its parsed form.
func (c *oauthClient) connectEndpoint(ctx context.Context, host pluginsdk.HostClient, pluginName, nodeID, userID string) (string, *url.URL, error) {
	if host == nil {
		return "", nil, errors.New("missing host context")
	}
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(nodeID) == "" {
		return "", nil, errors.WithStack(ErrUnknownConnect)
	}
	unlock := c.lock(offerLock(pluginName, nodeID, userID))
	defer unlock()
	offer, err := readOffer(ctx, host, pluginName, nodeID, userID)
	if err != nil {
		return "", nil, err
	}
	if offer == nil {
		return "", nil, errors.WithStack(ErrUnknownConnect)
	}
	if time.Since(offer.OfferedAt) > connectOfferTTL {
		// Expired: discarded now, or it would stay stored until a new offer
		// replaces it. The lock keeps a fresh offer from being written between
		// the read above and this deletion.
		if err := host.DeleteSecret(ctx, "~:"+userID, pluginName, nodeID, oauthEndpointKey(userID)); err != nil {
			slog.WarnContext(ctx, "mcp-bridge: could not discard the expired connect offer", slog.Any("error", err))
		}
		return "", nil, errors.WithStack(ErrUnknownConnect)
	}
	endpoint, err := parseEndpoint(offer.Endpoint)
	if err != nil {
		return "", nil, errors.Wrap(ErrUnknownConnect, err.Error())
	}
	return offer.Endpoint, endpoint, nil
}
