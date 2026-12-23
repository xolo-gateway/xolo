package config

import (
	"strings"
	"testing"
)

func TestParse_CatalogFollowRemove(t *testing.T) {
	t.Setenv("XOLO_SECRET_KEY", testSecretKey)

	conf, err := Parse()
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if !conf.Catalog.FollowRemove || conf.Catalog.FollowRemoveAfter != 7 {
		t.Errorf("defaults: remove %v after %d, want true after 7", conf.Catalog.FollowRemove, conf.Catalog.FollowRemoveAfter)
	}

	t.Setenv("XOLO_CATALOG_FOLLOW_REMOVE", "false")
	t.Setenv("XOLO_CATALOG_FOLLOW_REMOVE_AFTER", "0")
	if conf, err = Parse(); err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if conf.Catalog.FollowRemove || conf.Catalog.FollowRemoveAfter != 0 {
		t.Errorf("set: remove %v after %d, want false after 0", conf.Catalog.FollowRemove, conf.Catalog.FollowRemoveAfter)
	}
}

func TestValidate_RefusesANegativeCatalogRemovalCount(t *testing.T) {
	err := CatalogConfig{FollowRemoveAfter: -1}.Validate()
	if err == nil || !strings.Contains(err.Error(), "XOLO_CATALOG_FOLLOW_REMOVE_AFTER") {
		t.Fatalf("err = %v, want the negative count refused", err)
	}
}
