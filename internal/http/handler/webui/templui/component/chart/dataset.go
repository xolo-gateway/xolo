package chart

import "encoding/json"

// MarshalJSON writes the values Missing flags as null, which the chart
// leaves out rather than drawing at zero.
//
// The tooltip leaves them out too through a filter added by hand to the
// vendored init script, common/assets/js/chart.min.js: its tooltip options
// read `Ht={filter:t=>t.raw!=null,…}`, without which Chart.js lists a null
// point as "0". A new templui bundle must carry it over; TestChartScriptSkipsMissingValues
// fails otherwise.
func (d Dataset) MarshalJSON() ([]byte, error) {
	type plain Dataset
	if len(d.Missing) == 0 {
		return json.Marshal(plain(d))
	}
	data := make([]*float64, len(d.Data))
	for i := range d.Data {
		if i < len(d.Missing) && d.Missing[i] {
			continue
		}
		data[i] = &d.Data[i]
	}
	return json.Marshal(struct {
		plain
		Data []*float64 `json:"data"`
	}{plain(d), data})
}
