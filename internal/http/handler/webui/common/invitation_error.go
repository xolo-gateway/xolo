package common

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

// WriteInvitationError keeps absent, foreign and wrong-recipient invitations
// indistinguishable. Internal errors are logged, never included in the response.
func WriteInvitationError(w http.ResponseWriter, r *http.Request, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, port.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, port.ErrInvalid):
		HandleError(w, r, NewError(err.Error(), i18n.T(r.Context(), "error.invitation_invalid"), http.StatusBadRequest))
		return
	case errors.Is(err, port.ErrNotAllowed):
		status = http.StatusForbidden
	default:
		slog.ErrorContext(r.Context(), "invitation operation failed", slog.Any("error", err))
	}
	HandleError(w, r, NewHTTPError(status))
}
