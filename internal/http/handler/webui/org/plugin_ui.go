package org

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/port"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/middleware/locale"
	"github.com/xolo-gateway/xolo/internal/i18n"
	"github.com/xolo-gateway/xolo/internal/plugin"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
)

// servePluginUI reverse-proxies requests to a plugin's embedded HTTP server.
// Route: /{orgSlug}/plugins/{pluginName}/ui/{uiPath...}
//
// Headers injected into every upstream request:
//   - X-Xolo-Org-Id        — org UUID, used by the plugin to scope GetConfig/SaveConfig calls
//   - X-Xolo-Plugin-Base-Path — absolute prefix under which the browser reaches the plugin UI,
//     used by the plugin to construct correct relative URLs. It starts with the path of
//     X-Xolo-Public-Base-URL: an absolute URL is the origin of that URL followed by it.
//   - X-Xolo-User-Id       — the signed-in user, for plugins acting on their behalf
//   - X-Xolo-Public-Base-URL — public URL of the tenant, to build absolute URLs
//     (OAuth redirect URIs, links given to the user)
//   - X-Xolo-Locale        — language of the console page, as resolved by the host
//   - X-Xolo-Node-Id       — pipeline node instance ID (from the ?nodeId= query param), used
//     by the plugin to scope GetSecret/SetSecret calls to this node placement
//   - X-Xolo-Host-Capability — the capability the plugin hands back to the host: the
//     host answers it within this organization and this user only, for this request
//
// Redirects emitted by the plugin are rewritten to stay under the plugin's base path.
func (h *Handler) servePluginUI(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgSlug := r.PathValue("orgSlug")
	pluginName := r.PathValue("pluginName")
	user := httpCtx.User(ctx)
	if user == nil || httpCtx.TenantID(ctx) == "" || user.TenantID() != httpCtx.TenantID(ctx) {
		http.NotFound(w, r)
		return
	}

	if h.pluginManager == nil {
		http.NotFound(w, r)
		return
	}

	org, err := h.orgFromSlug(ctx, orgSlug)
	if err != nil {
		if errors.Is(err, port.ErrNotFound) {
			http.NotFound(w, r)
		} else {
			slog.ErrorContext(ctx, "plugin_ui_proxy: org lookup failed",
				slog.String("slug", orgSlug),
				slog.Any("error", err),
			)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		}
		return
	}

	families, err := pluginUIFamilies(ctx, user, org.ID())
	if err != nil {
		slog.ErrorContext(ctx, "plugin_ui_proxy: permission lookup failed",
			slog.String("org_id", string(org.ID())),
			slog.Any("error", err),
		)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	// The plugin UI reaches the host for this organization and this user
	// only: the config handed over by the editor, the node secrets of the
	// organization, held to the pipeline families the user may edit, and
	// the user's personal secrets (MCP OAuth tokens).
	uiPort, capability, release := h.pluginManager.GrantUI(pluginName, plugin.ScopeGrant{
		OrgID:            string(org.ID()),
		UserID:           string(user.ID()),
		SecretScopes:     []string{string(org.ID()), plugin.PersonalScope(string(user.ID()))},
		ConfigScopes:     []string{string(org.ID())},
		PipelineFamilies: families,
	})
	defer release()
	if uiPort == 0 {
		http.NotFound(w, r)
		return
	}

	target, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", uiPort))
	// The proxy is built with Rewrite only: NewSingleHostReverseProxy would
	// set the deprecated Director, which we replace entirely.
	proxy := &httputil.ReverseProxy{}

	// The path the browser sees: the plugin builds its links from it and its
	// redirections are put under it.
	pluginBasePath := strings.TrimSuffix(httpCtx.BaseURL(ctx).Path, "/") + fmt.Sprintf("/orgs/%s/plugins/%s/ui", orgSlug, pluginName)
	nodeID := r.URL.Query().Get("nodeId")

	proxy.Rewrite = func(pr *httputil.ProxyRequest) {
		pr.SetURL(target)
		req := pr.Out
		// Remove all client-supplied plugin context before injecting trusted values.
		for key := range req.Header {
			if strings.HasPrefix(strings.ToLower(key), "x-xolo-") {
				delete(req.Header, key)
			}
		}
		// Inject org context so the plugin can identify which org is making the request.
		req.Header.Set("X-Xolo-Org-Id", string(org.ID()))
		req.Header.Set("X-Xolo-Secret-Scope-Id", string(org.ID()))
		req.Header.Set(pluginsdk.CapabilityHeader, capability)
		// Inject the mount base path so the plugin can build correct relative/absolute URLs.
		req.Header.Set("X-Xolo-Plugin-Base-Path", pluginBasePath+"/")
		// The user and the public URL are always set, never forwarded from the
		// client: a plugin trusts them.
		req.Header.Del("X-Xolo-User-Id")
		if user := httpCtx.User(ctx); user != nil {
			req.Header.Set("X-Xolo-User-Id", string(user.ID()))
		}
		req.Header.Set("X-Xolo-Public-Base-URL", strings.TrimSuffix(httpCtx.BaseURL(ctx).String(), "/"))
		req.Header.Set(locale.Header, i18n.Language(ctx).String())
		// Inject the node instance ID so the plugin can scope GetSecret/SetSecret calls.
		if nodeID != "" {
			req.Header.Set("X-Xolo-Node-Id", nodeID)
		}
		// Rewrite the path to the plugin's internal path space.
		uiPath := r.PathValue("uiPath")
		if uiPath == "" {
			uiPath = "/"
		} else if uiPath[0] != '/' {
			uiPath = "/" + uiPath
		}
		req.URL.Path = uiPath
		req.URL.RawPath = ""
	}

	// Rewrite absolute redirects emitted by the plugin so they stay under
	// the plugin's base path in the parent application.
	proxy.ModifyResponse = func(resp *http.Response) error {
		loc := resp.Header.Get("Location")
		if loc == "" {
			return nil
		}
		locURL, err := url.Parse(loc)
		if err != nil {
			return nil
		}
		if locURL.IsAbs() || locURL.Path == "" {
			return nil
		}
		if locURL.Path[0] == '/' {
			locURL.Path = pluginBasePath + locURL.Path
			resp.Header.Set("Location", locURL.String())
		}
		return nil
	}

	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		slog.ErrorContext(r.Context(), "plugin_ui_proxy: upstream error",
			slog.String("plugin", pluginName),
			slog.Any("error", err),
		)
		http.Error(w, http.StatusText(http.StatusBadGateway), http.StatusBadGateway)
	}

	proxy.ServeHTTP(w, r)
}
