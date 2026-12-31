package model

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDateRangeActive(t *testing.T) {
	summer := DateRange{Start: "2027-07-01", End: "2027-07-31"}
	shutdown := DateRange{Start: "2026-12-24", End: "2027-01-02", Yearly: true}
	for _, tc := range []struct {
		name   string
		ranges []DateRange
		in     []string
		out    []string
	}{
		{"both bounds are included", []DateRange{summer}, []string{"2027-07-01", "2027-07-31"}, []string{"2027-06-30", "2027-08-01", "2028-07-10"}},
		{"open start", []DateRange{{End: "2027-01-31"}}, []string{"1999-01-01", "2027-01-31"}, []string{"2027-02-01"}},
		{"open end", []DateRange{{Start: "2027-02-01"}}, []string{"2027-02-01", "2040-01-01"}, []string{"2027-01-31"}},
		{"one day", []DateRange{{Start: "2027-05-06", End: "2027-05-06"}}, []string{"2027-05-06"}, []string{"2027-05-05", "2027-05-07"}},
		{"any period", []DateRange{summer, {Start: "2027-05-01", End: "2027-05-01", Yearly: true}}, []string{"2027-07-14", "2031-05-01"}, []string{"2027-05-02", "2031-07-14"}},
		{"yearly", []DateRange{{Start: "2027-07-01", End: "2027-07-31", Yearly: true}}, []string{"2020-07-01", "2035-07-31"}, []string{"2027-08-01"}},
		{"yearly across the new year", []DateRange{shutdown}, []string{"2026-12-24", "2030-12-31", "2031-01-02"}, []string{"2030-12-23", "2031-01-03", "2030-07-01"}},
		{"yearly to a leap day", []DateRange{{Start: "2028-02-10", End: "2028-02-29", Yearly: true}}, []string{"2027-02-28", "2028-02-29"}, []string{"2027-03-01"}},
		{"nearly a year across the new year", []DateRange{{Start: "2026-06-02", End: "2027-06-01", Yearly: true}}, []string{"2030-06-01", "2030-06-02"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := DateRangeNodeData{Ranges: tc.ranges}
			require.NoError(t, data.Check())
			for days, want := range map[*[]string]bool{&tc.in: true, &tc.out: false} {
				for _, day := range *days {
					at, err := time.Parse(time.DateOnly, day)
					require.NoError(t, err)
					require.Equal(t, want, data.Active(at), day)
					require.Equal(t, want, data.Active(at.Add(24*time.Hour-time.Second)), day)
				}
			}
		})
	}
}

func TestDateRangeCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		ranges []DateRange
		want   string
	}{
		"no period":            {nil, "no period"},
		"no bound":             {[]DateRange{{Start: "2027-01-01"}, {}}, "period 2: has neither"},
		"not a date":           {[]DateRange{{Start: "01/02/2027"}}, "is no date"},
		"impossible date":      {[]DateRange{{End: "2027-02-30"}}, "is no date"},
		"end before start":     {[]DateRange{{Start: "2027-02-02", End: "2027-02-01"}}, "ends before"},
		"yearly without end":   {[]DateRange{{Start: "2027-02-02", Yearly: true}}, "needs a start and an end"},
		"yearly over one year": {[]DateRange{{Start: "2027-02-02", End: "2028-02-02", Yearly: true}}, "shorter than a year"},
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorContains(t, DateRangeNodeData{Ranges: tc.ranges}.Check(), tc.want)
		})
	}
}
