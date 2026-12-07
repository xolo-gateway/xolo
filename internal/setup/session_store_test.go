package setup

import (
	"strings"
	"testing"
)

func TestSessionKeyPairs(t *testing.T) {
	random, err := sessionKeyPairs(nil)
	if err != nil || len(random) != 2 {
		t.Fatalf("a random pair encrypts the cookie: %d keys, %v", len(random), err)
	}
	if pairs, err := sessionKeyPairs([]string{"signing", strings.Repeat("b", 32)}); err != nil || len(pairs) != 2 {
		t.Fatalf("a valid pair: %d keys, %v", len(pairs), err)
	}
	if _, err := sessionKeyPairs([]string{"signing", "short"}); err == nil {
		t.Fatal("an encryption key of an invalid size is refused")
	}
}
