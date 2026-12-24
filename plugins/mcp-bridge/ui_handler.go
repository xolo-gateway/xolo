package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/a-h/templ"
	"github.com/xolo-gateway/xolo/internal/i18n"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	"github.com/xolo-gateway/xolo/plugins/internal/uilocale"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func newUIHandler(oauth *oauthClient) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", handleIndex)
	mux.HandleFunc("POST /api/config", handleSaveConfig)
	mux.HandleFunc("GET /connect", oauth.handleConnect)
	mux.HandleFunc("POST /connect", oauth.handleStartConnect)
	mux.HandleFunc("GET /callback", oauth.handleCallback)
	return uilocale.Handler(mux)
}

type uiPageData struct {
	BasePath     string
	OrgID        string
	NodeID       string
	Config       Config
	HasAuthValue bool
	Success      bool
	Error        string
}

func loadPageData(r *http.Request) (uiPageData, error) {
	ctx := r.Context()
	orgID := r.Header.Get("X-Xolo-Org-Id")
	scopeID := r.Header.Get("X-Xolo-Secret-Scope-Id")
	nodeID := r.Header.Get("X-Xolo-Node-Id")
	basePath := r.Header.Get("X-Xolo-Plugin-Base-Path")
	if basePath == "" {
		basePath = "/"
	}

	host := pluginsdk.HostClientFromContext(ctx)
	pluginName := pluginsdk.PluginNameFromContext(ctx)

	var raw string
	var hasAuthValue bool
	if host != nil && orgID != "" {
		var err error
		raw, err = host.GetConfig(ctx, orgID, pluginName)
		if err != nil {
			slog.WarnContext(ctx, "mcp-bridge/ui: failed to load config", slog.Any("error", err))
		}
		if nodeID != "" {
			_, found, err := host.GetSecret(ctx, scopeID, pluginName, nodeID, secretKeyAuthValue)
			if err != nil {
				slog.WarnContext(ctx, "mcp-bridge/ui: failed to check auth secret", slog.Any("error", err))
			}
			hasAuthValue = found
		}
	}

	cfg, err := parseConfig(raw)
	if err != nil {
		cfg = Config{}
	}

	return uiPageData{
		BasePath:     basePath,
		OrgID:        orgID,
		NodeID:       nodeID,
		Config:       cfg,
		HasAuthValue: hasAuthValue,
	}, nil
}

func handleIndex(w http.ResponseWriter, r *http.Request) {
	pd, err := loadPageData(r)
	if err != nil {
		httpError(w, err)
		return
	}
	pd.Success = r.URL.Query().Get("saved") == "1"
	renderTempl(w, r, page(pd))
}

func handleSaveConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgID := r.Header.Get("X-Xolo-Org-Id")
	scopeID := r.Header.Get("X-Xolo-Secret-Scope-Id")
	nodeID := r.Header.Get("X-Xolo-Node-Id")
	host := pluginsdk.HostClientFromContext(ctx)
	pluginName := pluginsdk.PluginNameFromContext(ctx)

	if host == nil || orgID == "" {
		http.Error(w, "missing host or org context", http.StatusBadRequest)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// The form action is a relative URL, so the browser does not carry over
	// the page's "?nodeId=" query string on submission (unlike X-Xolo-Org-Id,
	// which is derived from the URL path and stays present on every proxied
	// request). Fall back to the hidden form field set by page.templ.
	if nodeID == "" {
		nodeID = r.FormValue("nodeId")
	}

	timeoutSeconds, _ := strconv.Atoi(r.FormValue("timeout_seconds"))
	maxConsecutiveToolCalls, _ := strconv.Atoi(r.FormValue("max_consecutive_tool_calls"))
	cfg := Config{
		Endpoint:                strings.TrimSpace(r.FormValue("endpoint")),
		AuthMode:                r.FormValue("auth_mode"),
		PublicBaseURL:           r.Header.Get("X-Xolo-Public-Base-URL"),
		AuthHeaderName:          strings.TrimSpace(r.FormValue("auth_header_name")),
		ToolFilter:              splitNonEmpty(r.FormValue("tool_filter")),
		ToolPrefix:              strings.TrimSpace(r.FormValue("tool_prefix")),
		TimeoutSeconds:          timeoutSeconds,
		MaxConsecutiveToolCalls: maxConsecutiveToolCalls,
		Resources:               splitLines(r.FormValue("resources")),
		PrefetchTool:            strings.TrimSpace(r.FormValue("prefetch_tool")),
		PrefetchArguments:       strings.TrimSpace(r.FormValue("prefetch_arguments")),
		PrefetchResultTemplate:  r.FormValue("prefetch_result_template"),
		PrefetchLabel:           strings.TrimSpace(r.FormValue("prefetch_label")),
	}

	if _, err := parseEndpointTemplate(cfg.Endpoint); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := validateToolPrefix(cfg.ToolPrefix); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if cfg.AuthMode != AuthModeOAuth {
		cfg.AuthMode = AuthModeStatic
	}

	cfgJSON, err := json.Marshal(cfg)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// The auth value is a secret: stored via SetSecret (per node instance),
	// never persisted alongside the visible config JSON. Empty input leaves
	// the previously stored value untouched. It is written first: the host
	// may refuse it (PermissionDenied, when the control plane owns the
	// pipeline or the member may not edit it), and the config must not be saved without its credential.
	// For the same reason a credential sent without a node saves nothing.
	// The two writes are not atomic in either order: should SaveConfig fail
	// after it, the new credential stays with the previous configuration,
	// as the previous credential would stay with a new one the other way,
	// and the member is told the credential changed.
	authValue := r.FormValue("auth_value")
	if authValue != "" {
		if nodeID == "" {
			http.Error(w, "missing node context", http.StatusBadRequest)
			return
		}
		if err := host.SetSecret(ctx, scopeID, pluginName, nodeID, secretKeyAuthValue, authValue); err != nil {
			switch status.Code(err) {
			case codes.PermissionDenied:
				http.Error(w, i18n.T(ctx, "plugin.mcp_bridge.secret_managed"), http.StatusForbidden)
			case codes.InvalidArgument:
				http.Error(w, i18n.T(ctx, "plugin.mcp_bridge.secret_invalid"), http.StatusBadRequest)
			default:
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
			return
		}
	}

	if err := host.SaveConfig(ctx, orgID, pluginName, string(cfgJSON)); err != nil {
		// The member is told what changed; the operator needs the cause.
		slog.ErrorContext(ctx, "mcp-bridge/ui: could not save the configuration",
			slog.Any("error", err), slog.String("org_id", orgID), slog.String("node_id", nodeID),
			slog.Bool("credential_stored", authValue != ""))
		if authValue != "" {
			http.Error(w, i18n.T(ctx, "plugin.mcp_bridge.config_not_saved_after_secret"), http.StatusInternalServerError)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, "/?saved=1", http.StatusFound)
}

func authValuePlaceholder(hasValue bool) string {
	if hasValue {
		return "••••••••"
	}
	return ""
}

// zeroAsEmpty renders 0 as an empty string so the input shows its
// placeholder (the host-applied default) instead of a literal "0".
func zeroAsEmpty(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func splitNonEmpty(s string) []string {
	var out []string
	for part := range strings.SplitSeq(s, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// splitLines splits a textarea into its non-empty lines: the resources list is
// one URI per line, since a URI may contain the comma the tool filter splits on.
func splitLines(s string) []string {
	var out []string
	for line := range strings.SplitSeq(s, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

func httpError(w http.ResponseWriter, err error) {
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

func renderTempl(w http.ResponseWriter, r *http.Request, component templ.Component) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := component.Render(r.Context(), w); err != nil {
		slog.Error("mcp-bridge/ui: template render error", slog.Any("error", err))
	}
}
