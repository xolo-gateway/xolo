package profile

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	webcommon "github.com/xolo-gateway/xolo/internal/http/handler/webui/common"
	"github.com/xolo-gateway/xolo/internal/http/middleware/locale"
	"github.com/xolo-gateway/xolo/internal/i18n"
	"github.com/xolo-gateway/xolo/internal/plugin"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
)

// servePersonalPluginUI reverse-proxies plugin UI requests in the personal (no-org) context.
// Route: /plugins/{pluginName}/ui/{uiPath...}  (mounted under /profile/)
// Full URL in browser: /profile/plugins/{pluginName}/ui/...
func (h *Handler) servePersonalPluginUI(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	pluginName := r.PathValue("pluginName")

	if h.pluginManager == nil {
		webcommon.NotFound(w, r)
		return
	}

	user := httpCtx.User(ctx)
	if user == nil || httpCtx.TenantID(ctx) == "" || user.TenantID() != httpCtx.TenantID(ctx) {
		webcommon.NotFound(w, r)
		return
	}
	scopeID := plugin.PersonalScope(string(user.ID()))

	// The plugin UI reaches the host for the user's personal scope only, and
	// outside any organization.
	uiPort, capability, release := h.pluginManager.GrantUI(pluginName, plugin.ScopeGrant{
		UserID:       string(user.ID()),
		SecretScopes: []string{scopeID},
		ConfigScopes: []string{scopeID},
	})
	defer release()
	if uiPort == 0 {
		webcommon.NotFound(w, r)
		return
	}

	target, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", uiPort))
	// The proxy is built with Rewrite only: NewSingleHostReverseProxy would
	// set the deprecated Director, which we replace entirely.
	proxy := &httputil.ReverseProxy{}

	// The path the browser sees: the plugin builds its links from it and its
	// redirections are put under it.
	pluginBasePath := strings.TrimSuffix(httpCtx.BaseURL(r.Context()).Path, "/") + fmt.Sprintf("/profile/plugins/%s/ui", pluginName)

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
		req.Header.Set("X-Xolo-Org-Id", scopeID)
		req.Header.Set("X-Xolo-Secret-Scope-Id", scopeID)
		req.Header.Set(pluginsdk.CapabilityHeader, capability)
		req.Header.Set("X-Xolo-Plugin-Base-Path", pluginBasePath+"/")
		// The user and the public URL are always set, never forwarded from
		// the client: a plugin trusts them.
		req.Header.Del("X-Xolo-User-Id")
		if user != nil {
			req.Header.Set("X-Xolo-User-Id", string(user.ID()))
		}
		req.Header.Set("X-Xolo-Public-Base-URL", strings.TrimSuffix(httpCtx.BaseURL(ctx).String(), "/"))
		req.Header.Set(locale.Header, i18n.Language(ctx).String())
		if nodeID != "" {
			req.Header.Set("X-Xolo-Node-Id", nodeID)
		}
		uiPath := r.PathValue("uiPath")
		if uiPath == "" {
			uiPath = "/"
		} else if uiPath[0] != '/' {
			uiPath = "/" + uiPath
		}
		req.URL.Path = uiPath
		req.URL.RawPath = ""
	}

	proxy.ModifyResponse = func(resp *http.Response) error {
		loc := resp.Header.Get("Location")
		if loc == "" {
			return nil
		}
		locURL, err := url.Parse(loc)
		if err != nil || locURL.IsAbs() || locURL.Path == "" {
			return nil
		}
		if locURL.Path[0] == '/' {
			locURL.Path = pluginBasePath + locURL.Path
			resp.Header.Set("Location", locURL.String())
		}
		return nil
	}

	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		slog.ErrorContext(r.Context(), "personal_plugin_ui_proxy: upstream error",
			slog.String("plugin", pluginName),
			slog.Any("error", err),
		)
		webcommon.BadGateway(w, r)
	}

	proxy.ServeHTTP(w, r)
}
