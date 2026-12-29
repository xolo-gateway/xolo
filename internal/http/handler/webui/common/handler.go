package common

import (
	"embed"
	"io/fs"
	"net/http"

	"github.com/xolo-gateway/xolo/internal/http/handler/webui/templui/utils"
	"github.com/xolo-gateway/xolo/internal/http/static"
)

//go:embed assets/*
var assetsFS embed.FS

// The URLs of the assets name their content instead of the start-up time
// templui defaults to: they outlive a restart, and every replica gives the
// same.
func init() {
	utils.ScriptVersion = static.Digest(assetsFS)
}

type Handler struct {
	mux *http.ServeMux
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

func NewHandler() *Handler {
	handler := &Handler{
		mux: http.NewServeMux(),
	}

	assets, err := fs.Sub(assetsFS, "assets")
	if err != nil {
		panic(err)
	}

	handler.mux.Handle("GET /", static.Handler(assets, utils.ScriptVersion))

	return handler
}

var _ http.Handler = &Handler{}
