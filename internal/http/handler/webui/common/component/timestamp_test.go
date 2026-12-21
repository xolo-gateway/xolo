package component

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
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
