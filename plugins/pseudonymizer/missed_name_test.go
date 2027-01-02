package main

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/bornholm/go-anon/pkg/ner"
)

var fullNamePattern = regexp.MustCompile(`(?:Marie|Paul) Dupont`)

// fullNameRecognizer finds the full names only, like a model that misses a
// surname cited alone.
type fullNameRecognizer struct{}

func (fullNameRecognizer) Recognize(_ context.Context, text string) ([]ner.Entity, error) {
	var entities []ner.Entity
	for _, loc := range fullNamePattern.FindAllStringIndex(text, -1) {
		entities = append(entities, ner.Entity{Text: text[loc[0]:loc[1]], Type: ner.TypePER, Start: loc[0], End: loc[1], Confidence: 1})
	}
	return entities, nil
}

// A name the recognizer found once does not leave in clear where it misses it:
// not when two people share the surname, nor in a later message.
func TestPreRequest_MasksTheNamesTheRecognizerMisses(t *testing.T) {
	user := func(content string) map[string]any { return map[string]any{"role": "user", "content": content} }
	for name, messages := range map[string][]map[string]any{
		"surname shared by two people": {user("Marie Dupont et Paul Dupont ont signé. Il faut que Dupont rappelle demain.")},
		"same person cited twice":      {user("Marie Dupont a signé. Marie Dupont part demain. Dupont rappelle mardi.")},
		"surname in a later message":   {user("Marie Dupont a signé le bail."), user("Il faut que Dupont rappelle demain.")},
		"full name in a later message": {user("Marie Dupont a signé le bail."), user("marie dupont rappelle demain.")},
	} {
		t.Run(name, func(t *testing.T) {
			out, _ := preRequestWithRecognizer(t, fullNameRecognizer{}, messages)
			if !out.Allowed {
				t.Fatalf("request refused: %+v", out)
			}
			got := out.ModifiedMessagesJson
			if !strings.Contains(got, "⟦") || strings.Contains(strings.ToLower(got), "dupont") {
				t.Errorf("want every mention of the name masked: %s", got)
			}
		})
	}
}

// A surname two people share could be either's: cited alone it takes a
// placeholder of its own, and comes back as it was written, not as one of the
// two full names.
func TestPreRequest_SharedSurnameKeepsItsOwnPlaceholder(t *testing.T) {
	out, _ := preRequestWithRecognizer(t, fullNameRecognizer{}, []map[string]any{
		{"role": "user", "content": "Marie Dupont et Paul Dupont ont signé. Il faut que Dupont rappelle demain."},
	})
	marie, paul := placeholderOf(t, out.NodeState, "Marie Dupont"), placeholderOf(t, out.NodeState, "Paul Dupont")
	surname := placeholderOf(t, out.NodeState, "Dupont")
	if surname == marie || surname == paul || marie == paul {
		t.Errorf("want three distinct placeholders, got %q, %q and %q", marie, paul, surname)
	}
	if want := "Il faut que " + surname + " rappelle"; !strings.Contains(out.ModifiedMessagesJson, want) {
		t.Errorf("want %q in %s", want, out.ModifiedMessagesJson)
	}
	res, _ := postResponseWithState(t, out.NodeState, surname+" rappellera "+marie+".", "")
	if got, want := res.ModifiedResponseContent, "Dupont rappellera Marie Dupont."; got != want {
		t.Errorf("answer = %q, want %q", got, want)
	}
}
