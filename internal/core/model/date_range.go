package model

import (
	"time"

	"github.com/pkg/errors"
)

// DateRangeNodeData is the Data payload for NodeTypeDateRange.
type DateRangeNodeData struct {
	// Timezone (IANA) the current day is read in; defaults to UTC.
	Timezone string `json:"timezone,omitempty"`
	// Ranges are the periods of the node, active during any of them.
	Ranges []DateRange `json:"ranges"`
}

// DateRange is a period of whole days, both bounds included. A bound left
// empty leaves the period open on its side.
type DateRange struct {
	// Start and End are days, "YYYY-MM-DD".
	Start string `json:"start,omitempty"`
	End   string `json:"end,omitempty"`
	// Yearly repeats the period every year, whatever the year of its bounds:
	// it needs both, less than a year apart. It may span the new year.
	Yearly bool `json:"yearly,omitempty"`
}

// Check reports what makes the settings unusable, the time zone aside: its
// name can only be checked where the time zone database is.
func (d DateRangeNodeData) Check() error {
	if len(d.Ranges) == 0 {
		return errors.New("has no period")
	}
	for i, r := range d.Ranges {
		if err := r.check(); err != nil {
			return errors.Wrapf(err, "period %d", i+1)
		}
	}
	return nil
}

func (r DateRange) check() error {
	if r.Start == "" && r.End == "" {
		return errors.New("has neither start nor end")
	}
	var bounds [2]time.Time
	for i, day := range []string{r.Start, r.End} {
		if day == "" {
			continue
		}
		var err error
		if bounds[i], err = time.Parse(time.DateOnly, day); err != nil {
			return errors.Errorf("%q is no date, expected YYYY-MM-DD", day)
		}
	}
	start, end := bounds[0], bounds[1]
	switch {
	case r.Start == "" || r.End == "":
		if r.Yearly {
			return errors.New("repeats every year, it needs a start and an end")
		}
	case end.Before(start):
		return errors.New("ends before it starts")
	case r.Yearly && !end.Before(start.AddDate(1, 0, 0)):
		return errors.New("repeats every year, it must be shorter than a year")
	}
	return nil
}

// Active reports whether the day of now, in the location it carries, is in
// one of the periods. The settings must have passed Check.
func (d DateRangeNodeData) Active(now time.Time) bool {
	day := now.Format(time.DateOnly)
	for _, r := range d.Ranges {
		if r.contains(day) {
			return true
		}
	}
	return false
}

// contains compares days as text: written alike, they sort as the dates do.
func (r DateRange) contains(day string) bool {
	if !r.Yearly {
		return (r.Start == "" || day >= r.Start) && (r.End == "" || day <= r.End)
	}
	const year = len("2006-")
	day, start, end := day[year:], r.Start[year:], r.End[year:]
	if r.Start[:year] != r.End[:year] {
		// Across the new year.
		return day >= start || day <= end
	}
	return day >= start && day <= end
}
