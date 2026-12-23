package main

import (
	"context"
	"strings"
	"testing"

	"github.com/bornholm/go-anon/pkg/anonymizer"
	"github.com/bornholm/go-anon/pkg/ner"
)

// fullNameRecognizer finds the full name of text and nothing else, typed as
// asked: the lone surname further on is the occurrence a detector missed.
type fullNameRecognizer struct {
	name string
	typ  ner.EntityType
}

func (r fullNameRecognizer) Recognize(_ context.Context, text string) ([]ner.Entity, error) {
	i := strings.Index(text, r.name)
	if i < 0 {
		return nil, nil
	}
	return []ner.Entity{{Text: r.name, Type: r.typ, Start: i, End: i + len(r.name), Confidence: 1}}, nil
}

// filtered applies the plugin's filters to what a recognizer found, as the
// indecis recognizer does.
type filtered struct {
	rec     anonymizer.Recognizer
	filters []ner.EntityFilter
}

func (f filtered) Recognize(ctx context.Context, text string) ([]ner.Entity, error) {
	entities, err := f.rec.Recognize(ctx, text)
	for _, filter := range f.filters {
		entities = filter(text, entities)
	}
	return entities, err
}

// go-anon's passes on names only read PER: a person the indecis model types
// PERSON reaches none of them, and a surname the detector missed stays in
// clear (#385).
func TestPersonAsPER_LetsGoAnonCompleteANameTheDetectorMissed(t *testing.T) {
	const text = "Erwan Kerjean a signé le devis. Kerjean rappelle demain."
	anonymize := func(rec anonymizer.Recognizer) string {
		t.Helper()
		res, err := anonymizer.New(rec, anonymizerConfig(Config{Strategy: "tag"})).Anonymize(context.Background(), text)
		if err != nil {
			t.Fatal(err)
		}
		return res.Text
	}

	asCRF := anonymize(fullNameRecognizer{"Erwan Kerjean", ner.TypePER})
	if strings.Contains(asCRF, "Kerjean") {
		t.Fatalf("typed PER, the lone surname is expected to be replaced: %q", asCRF)
	}

	raw := anonymize(fullNameRecognizer{"Erwan Kerjean", typePerson})
	if !strings.Contains(raw, "Kerjean") {
		t.Fatalf("typed PERSON and unfiltered, the lone surname was expected in clear (go-anon changed?): %q", raw)
	}

	fixed := anonymize(filtered{fullNameRecognizer{"Erwan Kerjean", typePerson}, []ner.EntityFilter{personAsPER()}})
	if strings.Contains(fixed, "Kerjean") {
		t.Errorf("a surname the detector missed stays in clear: %q", fixed)
	}
	if !strings.Contains(fixed, "PERSON_") {
		t.Errorf("the placeholder keeps its PERSON label: %q", fixed)
	}
}

// The other types of the indecis model are left as they are.
func TestPersonAsPER_OnlyRetypesPersons(t *testing.T) {
	in := []ner.Entity{{Text: "Erwan Kerjean", Type: typePerson}, {Text: "AB-1234", Type: typeCode}, {Text: "Daoulas", Type: ner.TypeLOC}}
	out := personAsPER()("", in)
	if out[0].Type != ner.TypePER || out[1].Type != typeCode || out[2].Type != ner.TypeLOC {
		t.Errorf("types after the filter: %v, %v, %v", out[0].Type, out[1].Type, out[2].Type)
	}
}
