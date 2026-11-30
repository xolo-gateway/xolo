package chart

import (
	"encoding/json"
	"testing"
)

func TestDatasetMissingValues(t *testing.T) {
	out, err := json.Marshal(Dataset{Label: "p95", Data: []float64{1.5, 0, 2}, Missing: []bool{false, true}})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(out), `{"label":"p95","data":[1.5,null,2]}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	plain, _ := json.Marshal(Dataset{Data: []float64{0}})
	if got, want := string(plain), `{"label":"","data":[0]}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
