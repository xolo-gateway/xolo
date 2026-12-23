package main

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

// connectPageData describes an authorization of an MCP server by a user.
type connectPageData struct {
	BasePath string
	NodeID   string
	Endpoint string
	Host     string
	Done     bool
	Error    string
	// Changed tells the user the server to authorize is no longer the one
	// the page showed them.
	Changed bool
}

// handleConnect asks the user to confirm the authorization: the link comes
// from a tool call, the server it names is shown before going further. The
// link names the node only; the endpoint is the one recorded for the user
// when the link was given.
func (o *oauthClient) handleConnect(w http.ResponseWriter, r *http.Request) {
	pd, _, ok := o.resolveConnect(w, r, r.URL.Query().Get("nodeId"))
	if ok {
		renderTempl(w, r, connectPage(pd))
	}
}

// handleStartConnect registers Xolo on the authorization server of the MCP
// server and sends the user there.
func (o *oauthClient) handleStartConnect(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	pd, userID, ok := o.resolveConnect(w, r, r.FormValue("nodeId"))
	if !ok {
		return
	}
	// The user consented to the server the page showed: if the offer changed
	// since, they confirm the new one first.
	if r.FormValue("endpoint") != pd.Endpoint {
		w.WriteHeader(http.StatusConflict)
		pd.Changed = true
		renderTempl(w, r, connectPage(pd))
		return
	}
	publicBaseURL := r.Header.Get("X-Xolo-Public-Base-URL")
	if publicBaseURL == "" {
		w.WriteHeader(http.StatusBadRequest)
		pd.Error = i18n.T(ctx, "plugin.mcp_bridge.connect.invalid_link")
		renderTempl(w, r, connectPage(pd))
		return
	}

	redirectURI, err := callbackURL(publicBaseURL, pd.BasePath)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		pd.Error = i18n.T(ctx, "plugin.mcp_bridge.connect.invalid_link")
		renderTempl(w, r, connectPage(pd))
		return
	}
	authURL, err := o.start(ctx, userID, pd.NodeID, pd.Endpoint, redirectURI)
	if err != nil {
		slog.WarnContext(ctx, "mcp-bridge/ui: could not start the authorization", slog.Any("error", err))
		w.WriteHeader(http.StatusBadGateway)
		pd.Error = i18n.T(ctx, "plugin.mcp_bridge.connect.unsupported", err.Error())
		renderTempl(w, r, connectPage(pd))
		return
	}
	http.Redirect(w, r, authURL, http.StatusFound)
}

// resolveConnect loads the endpoint the signed-in user was offered to
// authorize for the node. On failure it renders the error page and reports
// false.
func (o *oauthClient) resolveConnect(w http.ResponseWriter, r *http.Request, nodeID string) (connectPageData, string, bool) {
	ctx := r.Context()
	userID := r.Header.Get("X-Xolo-User-Id")
	pd := connectPageData{BasePath: basePath(r), NodeID: nodeID}

	host, pluginName := o.host(ctx)
	raw, endpoint, err := o.connectEndpoint(ctx, host, pluginName, nodeID, userID)
	if err != nil {
		status, message := http.StatusInternalServerError, "plugin.mcp_bridge.connect.failed"
		if errors.Is(err, ErrUnknownConnect) {
			status, message = http.StatusBadRequest, "plugin.mcp_bridge.connect.expired_link"
		} else {
			slog.WarnContext(ctx, "mcp-bridge/ui: could not resolve the endpoint", slog.Any("error", err))
		}
		w.WriteHeader(status)
		pd.Error = i18n.T(ctx, message)
		renderTempl(w, r, connectPage(pd))
		return pd, "", false
	}
	pd.Endpoint, pd.Host = raw, endpoint.Host
	return pd, userID, true
}

// handleCallback stores the token of the user coming back from the
// authorization server.
func (o *oauthClient) handleCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := r.URL.Query()
	pd := connectPageData{BasePath: basePath(r)}

	if e := query.Get("error"); e != "" {
		w.WriteHeader(http.StatusForbidden)
		pd.Error = i18n.T(ctx, "plugin.mcp_bridge.connect.denied", e)
		renderTempl(w, r, connectPage(pd))
		return
	}

	host, pluginName := o.host(ctx)
	if host == nil {
		http.Error(w, "missing host context", http.StatusInternalServerError)
		return
	}
	pending, err := o.complete(ctx, host, pluginName, r.Header.Get("X-Xolo-User-Id"), query.Get("state"), query.Get("code"))
	if err != nil {
		slog.WarnContext(ctx, "mcp-bridge/ui: could not complete the authorization", slog.Any("error", err))
		status := http.StatusBadGateway
		if errors.Is(err, ErrUnknownAuthorization) {
			status = http.StatusBadRequest
		}
		w.WriteHeader(status)
		pd.Error = i18n.T(ctx, "plugin.mcp_bridge.connect.failed")
		renderTempl(w, r, connectPage(pd))
		return
	}

	pd.Done, pd.NodeID, pd.Endpoint = true, pending.nodeID, pending.token.Endpoint
	if endpoint, err := parseEndpoint(pd.Endpoint); err == nil {
		pd.Host = endpoint.Host
	}
	renderTempl(w, r, connectPage(pd))
}

func parseEndpoint(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, errors.New("invalid endpoint")
	}
	return u, nil
}

// callbackURL is the redirect URI of the authorization: the origin of the
// public base URL, then the plugin base path. That path is the one the browser
// sees, so it already carries the path of the public base URL.
func callbackURL(publicBaseURL, basePath string) (string, error) {
	u, err := url.Parse(publicBaseURL)
	if err != nil {
		return "", err
	}
	u.Path, u.RawPath = strings.TrimSuffix(basePath, "/")+"/callback", ""
	u.RawQuery, u.Fragment = "", ""
	return u.String(), nil
}

func basePath(r *http.Request) string {
	if p := r.Header.Get("X-Xolo-Plugin-Base-Path"); p != "" {
		return p
	}
	return "/"
}
