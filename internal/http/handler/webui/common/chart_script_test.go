package common

import (
	"strings"
	"testing"
)

// The init script of the vendored chart bundle carries a tooltip filter
// added by hand, which leaves the missing values of a dataset (see
// chart.Dataset.Missing) out of the tooltip: a new bundle must keep it.
func TestChartScriptSkipsMissingValues(t *testing.T) {
	script, err := assetsFS.ReadFile("assets/js/chart.min.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(script), "filter:t=>t.raw!=null,") {
		t.Error("the chart init script lost its tooltip filter of missing values: hovering a gap reads 0")
	}
}
