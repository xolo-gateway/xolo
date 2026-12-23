package component

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/a-h/templ"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

// inZone runs the test with the server in the given zone.
func inZone(t *testing.T, name string) {
	t.Helper()
	zone, err := time.LoadLocation(name)
	if err != nil {
		t.Skipf("zone %s unavailable: %v", name, err)
	}
	previous := time.Local
	time.Local = zone
	t.Cleanup(func() { time.Local = previous })
}

// A SQLite row comes back with the offset it was written with: the text must
// be in the server's zone anyway, and say which.
func TestFormatTimeUsesTheServerZoneAndNamesIt(t *testing.T) {
	inZone(t, "Europe/Paris")
	writtenInUTC := time.Date(2026, 12, 21, 9, 38, 20, 0, time.UTC)
	writtenInParis := writtenInUTC.In(time.FixedZone("", 3600))

	for _, at := range []time.Time{writtenInUTC, writtenInParis} {
		if got, want := FormatTime(at, "2006-01-02 15:04:05"), "2026-12-21 10:38:20 UTC+01:00"; got != want {
			t.Errorf("FormatTime(%s) = %q, want %q", at, got, want)
		}
	}
}

func TestFormatTimeLeavesADateUnlabelled(t *testing.T) {
	inZone(t, "Europe/Paris")
	// 23:30 UTC is already the next day in Paris.
	at := time.Date(2026, 12, 21, 23, 30, 0, 0, time.UTC)
	if got, want := FormatTime(at, "02/01/2006"), "22/12/2026"; got != want {
		t.Errorf("FormatTime = %q, want %q", got, want)
	}
}

func TestTimeCarriesTheInstantForTheBrowser(t *testing.T) {
	inZone(t, "Europe/Paris")
	at := time.Date(2026, 12, 21, 10, 38, 20, 0, time.FixedZone("", 3600))

	var out bytes.Buffer
	if err := Time(at, "02/01 15:04:05").Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	want := `<time datetime="2026-12-21T09:38:20Z" data-xolo-time="02/01 15:04:05">21/12 10:38:20 UTC+01:00</time>`
	if got := out.String(); got != want {
		t.Errorf("Time rendered\n%s\nwant\n%s", got, want)
	}
}

func TestTimePhraseFillsTheSlotsInOrder(t *testing.T) {
	inZone(t, "UTC")
	first := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	second := first.Add(time.Hour)

	var out bytes.Buffer
	message := "from " + TimeSlot + " to " + TimeSlot + "."
	if err := TimePhrase(message, At(first, "15:04"), At(second, "15:04")).Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, part := range []string{
		`from <time datetime="2026-12-21T09:00:00Z"`,
		` to <time datetime="2026-12-21T10:00:00Z"`,
		`</time>.`,
	} {
		if !strings.Contains(got, part) {
			t.Errorf("TimePhrase rendered %s, missing %s", got, part)
		}
	}
	if strings.Contains(got, TimeSlot) {
		t.Errorf("TimePhrase left a slot in %s", got)
	}
}

// A day picked in a form is stored as midnight UTC: west of UTC, converting it
// would show the day before.
func TestFormatDayKeepsTheDayPicked(t *testing.T) {
	picked, err := time.Parse("2006-01-02", "2026-12-31")
	if err != nil {
		t.Fatal(err)
	}
	for _, zone := range []string{"America/New_York", "Europe/Paris", "UTC"} {
		t.Run(zone, func(t *testing.T) {
			inZone(t, zone)
			// PostgreSQL returns the value in the server's zone.
			for _, at := range []time.Time{picked, picked.Local()} {
				if got, want := FormatDay(at, "2006-01-02"), "2026-12-31"; got != want {
					t.Errorf("FormatDay(%s) = %q, want %q", at, got, want)
				}
			}
		})
	}
}

// timeCall matches a call that hands a layout to Time, MonoTime, At or
// FormatTime of this package, bare or behind one of the names it is imported
// under, and captures that last argument. A method of the same name on another
// value (x.Time(a, b)) is not one of them. FormatDay is left out on purpose:
// the browser never fills its layout.
var timeCall = regexp.MustCompile(`(?m)(?:^|[^.\w])(?:(?:common|commonComp)\.)?(?:Time|MonoTime|At|FormatTime)\((?:[^()]|\([^()]*\))*,\s*([^,()]+)\)`)

func TestTimeCallOnlyMatchesThisPackage(t *testing.T) {
	for source, want := range map[string]bool{
		`@common.MonoTime(rec.CreatedAt(), "02/01 15:04:05")`: true,
		`commonComp.At(h.OldestIncident, "02/01/2006 15:04")`: true,
		`@Time(vm.CreatedAt, "2006-01-02 15:04")`:             true,
		`commonComp.FormatTime(latest, "15:04")`:              true,
		`clock.Time(a, "15:04")`:                              false,
		`series.At(i, "x")`:                                   false,
		`common.FormatDay(*inv.ExpiresAt(), "2006-01-02")`:    false,
		`view.Incident.StartedAt(), "2006-01-02 15:04:05")`:   false,
	} {
		if got := timeCall.MatchString(source); got != want {
			t.Errorf("timeCall matches %q: %v, want %v", source, got, want)
		}
	}
}

// A translation that lost its verb must not hide the timestamp, nor show the
// printer's diagnostic. The messages come from i18n.T, as at the call sites.
// A message without any verb comes back as it is, the slot dropped; one that
// keeps some verbs hands the others back inside `%!(EXTRA string=…)`.
func TestTimePhraseKeepsAStampWithoutSlot(t *testing.T) {
	inZone(t, "UTC")
	ctx := context.Background()
	first := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	second := first.Add(time.Hour)
	const (
		firstTime  = `<time datetime="2026-12-21T09:00:00Z" data-xolo-time="15:04">09:00 UTC+00:00</time>`
		secondTime = `<time datetime="2026-12-21T10:00:00Z" data-xolo-time="15:04">10:00 UTC+00:00</time>`
	)
	// A message of the catalog without a verb, and one with a single verb.
	verbless := i18n.T(ctx, "admin.exchange_rates.never_synced")
	oneVerb := strings.Split(i18n.T(ctx, "admin.health.incidents.oldest", TimeSlot), TimeSlot)
	if strings.Contains(verbless, "%") || len(oneVerb) != 2 {
		t.Fatalf("the catalog messages this test relies on changed: %q, %q", verbless, oneVerb)
	}

	for name, test := range map[string]struct {
		message string
		stamps  []Stamp
		want    string
	}{
		"no verb for one stamp": {
			message: i18n.T(ctx, "admin.exchange_rates.never_synced", TimeSlot),
			stamps:  []Stamp{At(first, "15:04")},
			want:    templ.EscapeString(verbless) + " " + firstTime,
		},
		"no verb for two stamps": {
			message: i18n.T(ctx, "admin.exchange_rates.never_synced", TimeSlot, TimeSlot),
			stamps:  []Stamp{At(first, "15:04"), At(second, "15:04")},
			want:    templ.EscapeString(verbless) + " " + firstTime + " " + secondTime,
		},
		"one verb for two stamps": {
			message: i18n.T(ctx, "admin.health.incidents.oldest", TimeSlot, TimeSlot),
			stamps:  []Stamp{At(first, "15:04"), At(second, "15:04")},
			want:    templ.EscapeString(oneVerb[0]) + firstTime + templ.EscapeString(oneVerb[1]) + " " + secondTime,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Logf("i18n.T returned %q", test.message)
			var out bytes.Buffer
			if err := TimePhrase(test.message, test.stamps...).Render(ctx, &out); err != nil {
				t.Fatal(err)
			}
			if got := out.String(); got != test.want {
				t.Errorf("TimePhrase rendered\n%s\nwant\n%s", got, test.want)
			}
		})
	}
}

// A layout may also come from the catalogs, which TestEveryTimeLayoutIsOneTheBrowserCanFill
// does not see: each language must give one the browser can fill.
func TestEveryTranslatedTimeLayoutIsOneTheBrowserCanFill(t *testing.T) {
	layouts := map[string]bool{"2006-01-02": true, "02/01/2006": true, "01/02/2006": true}
	for _, language := range []string{"en", "es", "fr"} {
		content, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "i18n", "locales", language+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var messages map[string]any
		if err := json.Unmarshal(content, &messages); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"admin.enrollment.date_layout", "profile.date_layout"} {
			if layout, _ := messages[key].(string); !layouts[layout] {
				t.Errorf("%s: %s is %q, which the browser may not fill", language, key, layout)
			}
		}
	}
}

// xolo.js only fills the numeric elements 2006, 01, 02, 15, 04 and 05, and
// FormatTime names the zone when it finds 15: a layout with another element
// (a month name, a 12-hour clock, a zone) would be half converted in the
// browser, or labelled wrongly. Every call site must spell such a layout out.
func TestEveryTimeLayoutIsOneTheBrowserCanFill(t *testing.T) {
	elements := strings.NewReplacer("2006", "", "01", "", "02", "", "15", "", "04", "", "05", "")
	root := filepath.Join("..", "..")
	calls := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if name == "templui" || name == "assets" {
				return filepath.SkipDir
			}
			return nil
		}
		source := strings.HasSuffix(name, ".templ") ||
			strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_templ.go") && !strings.HasSuffix(name, "_test.go")
		if !source || strings.HasPrefix(name, "timestamp.") {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, match := range timeCall.FindAllStringSubmatch(string(content), -1) {
			calls++
			layout, err := strconv.Unquote(strings.TrimSpace(match[1]))
			if err != nil {
				t.Errorf("%s: %s does not spell its layout out as a string literal", path, match[0])
				continue
			}
			if rest := elements.Replace(layout); strings.ContainsAny(rest, "0123456789") || strings.IndexFunc(rest, unicode.IsLetter) >= 0 {
				t.Errorf("%s: layout %q has an element other than 2006, 01, 02, 15, 04 and 05", path, layout)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls < 10 {
		t.Errorf("found %d timestamp call sites, the pattern no longer matches them", calls)
	}
}

// timePhraseCall matches a call to TimePhrase up to the end of its line: the
// call sites hold on one.
var timePhraseCall = regexp.MustCompile(`(?m)(?:^|[^.\w])(?:(?:common|commonComp)\.)?TimePhrase\(.*$`)

// TimePhrase cannot render a slot it has no stamp for: the sentence would lose
// its timestamp without a sign. Every call site must hand as many stamps as it
// marks slots; the i18n tests then hold the translations to that count.
func TestEveryTimePhraseFillsItsSlots(t *testing.T) {
	slots := regexp.MustCompile(`\bTimeSlot\b`)
	stamps := regexp.MustCompile(`(?:^|[^.\w])(?:(?:common|commonComp)\.)?At\(`)
	calls := 0
	err := filepath.WalkDir(filepath.Join("..", ".."), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".templ") || strings.HasPrefix(entry.Name(), "timestamp.") {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, call := range timePhraseCall.FindAllString(string(content), -1) {
			calls++
			if s, a := len(slots.FindAllString(call, -1)), len(stamps.FindAllString(call, -1)); s == 0 || s != a {
				t.Errorf("%s: %s marks %d slots for %d stamps", path, strings.TrimSpace(call), s, a)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls < 3 {
		t.Errorf("found %d TimePhrase call sites, the pattern no longer matches them", calls)
	}
}

func TestFormatTimeNamesTheZoneOfAnyTimeOfDay(t *testing.T) {
	inZone(t, "Europe/Paris")
	at := time.Date(2026, 12, 21, 9, 38, 20, 0, time.UTC)
	for layout, want := range map[string]string{
		"15:04": "10:38 UTC+01:00",
		"04:05": "38:20 UTC+01:00",
		"05":    "20 UTC+01:00",
	} {
		if got := FormatTime(at, layout); got != want {
			t.Errorf("FormatTime(%q) = %q, want %q", layout, got, want)
		}
	}
}
