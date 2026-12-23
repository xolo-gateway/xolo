package config

import (
	"time"

	"github.com/pkg/errors"
)

// CatalogConfig points at the open model catalog (github.com/xolo-gateway/catalog)
// the provider pages import from and the model form pre-fills from. Xolo
// embeds no copy of it: it reads the release at URL, and the import and
// pre-fill are offered only while the catalog is enabled and has a URL.
type CatalogConfig struct {
	Enabled         bool          `env:"ENABLED" envDefault:"true"`
	URL             string        `env:"URL" envDefault:"https://github.com/xolo-gateway/catalog/releases/latest/download/catalog.json"`
	RefreshInterval time.Duration `env:"REFRESH_INTERVAL" envDefault:"24h"`
	// Follow keeps the models imported from the catalog up to date with its
	// releases: a value a release changes is written to the models that still
	// hold the one they were imported with.
	Follow bool `env:"FOLLOW" envDefault:"true"`
	// FollowRemove has following the catalog disable a model whose offering a
	// release no longer lists, while it still has the provider, and remove it
	// after FollowRemoveAfter consecutive releases without it. A model still
	// referenced is disabled but kept. false leaves such models as they are.
	FollowRemove bool `env:"FOLLOW_REMOVE" envDefault:"true"`
	// FollowRemoveAfter is how many consecutive releases without the offering
	// remove the model; 0 only disables it.
	FollowRemoveAfter int `env:"FOLLOW_REMOVE_AFTER" envDefault:"7"`
}

// Validate refuses a negative FollowRemoveAfter.
func (c CatalogConfig) Validate() error {
	if c.FollowRemoveAfter < 0 {
		return errors.Errorf("XOLO_CATALOG_FOLLOW_REMOVE_AFTER must be 0 or more, got %d", c.FollowRemoveAfter)
	}
	return nil
}
