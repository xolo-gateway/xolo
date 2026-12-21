package component

import (
	"context"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/a-h/templ"
)

// TimeSlot stands for a timestamp in a translated sentence handed to
// TimePhrase: pass it as the argument the message formats.
const TimeSlot = "\uFFFC"

// Stamp is an instant and the layout it is shown in.
type Stamp struct {
	At     time.Time
	Layout string
}

// At pairs an instant with its layout, for TimePhrase.
func At(t time.Time, layout string) Stamp {
	return Stamp{At: t, Layout: layout}
}

// FormatTime renders t for a reader who cannot be asked their time zone: in
// the server's zone, whatever location t carries — a SQLite row keeps the
// offset it was written with — and stating that zone when the layout shows a
// time of day: an hour, a minute or a second.
//
// It is the text Time falls back to, and what a timestamp that cannot be an
// element (a CSV cell, a plain-text banner) should use.
func FormatTime(t time.Time, layout string) string {
	local := t.Local()
	if !strings.Contains(layout, "15") && !strings.Contains(layout, "04") && !strings.Contains(layout, "05") {
		return local.Format(layout)
	}
	return local.Format(layout + " UTC-07:00")
}

// FormatDay renders a calendar day: a value a form took as a day and stored as
// midnight UTC, like the expiry of an invitation or of a personal token. It is
// read back in UTC and never converted — neither Time nor FormatTime fit: in a
// zone west of UTC, the server's or the viewer's, the day picked would show as
// the one before.
func FormatDay(t time.Time, layout string) string {
	return t.UTC().Format(layout)
}

// timeAttr is the machine-readable instant xolo.js converts.
func timeAttr(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

// unslotted matches the diagnostic a printer writes for the arguments its
// message has no verb for, when a TimeSlot is one of them.
var unslotted = regexp.MustCompile(`%!\(EXTRA [^()]*` + TimeSlot + `[^()]*\)`)

// TimePhrase renders a translated sentence whose timestamps are converted like
// Time. The message is formatted with TimeSlot in place of each timestamp, and
// the stamps fill the slots in order:
//
//	@TimePhrase(i18n.T(ctx, "some.key", TimeSlot), At(t, "2006-01-02 15:04"))
//
// A stamp left without a slot, by a translation that lost its verb, is written
// after the sentence rather than dropped: a misplaced timestamp is read, a
// missing one is not noticed. The translation does not simply come back
// without its slot then: the printer appends the argument it had no verb for
// as a diagnostic, `%!(EXTRA string=…)`, which still holds the mark. That
// diagnostic is removed first (unslotted).
//
// It is written by hand: a templ loop would put a space around each element,
// hence before the punctuation that follows a timestamp.
func TimePhrase(message string, stamps ...Stamp) templ.Component {
	return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		segments := strings.Split(unslotted.ReplaceAllString(message, ""), TimeSlot)
		for i, segment := range segments {
			if i > 0 && i <= len(stamps) {
				if err := Time(stamps[i-1].At, stamps[i-1].Layout).Render(ctx, w); err != nil {
					return err
				}
			}
			if _, err := io.WriteString(w, templ.EscapeString(segment)); err != nil {
				return err
			}
		}
		for _, stamp := range stamps[min(len(stamps), len(segments)-1):] {
			if _, err := io.WriteString(w, " "); err != nil {
				return err
			}
			if err := Time(stamp.At, stamp.Layout).Render(ctx, w); err != nil {
				return err
			}
		}
		return nil
	})
}
