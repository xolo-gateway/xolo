package config

import (
	"net/url"

	"github.com/pkg/errors"
)

// Documentation points at the documentation site the pipeline editor links
// its nodes to.
type Documentation struct {
	// Enabled shows the documentation links, those the plugins declare
	// included: false suits an instance whose users have no Internet access.
	Enabled bool `env:"ENABLED" envDefault:"true"`
	// URL is the root of the site.
	URL string `env:"URL,expand" envDefault:"https://xolo-gateway.org"`
}

func (c Documentation) Validate() error {
	if !c.Enabled {
		return nil
	}
	if u, err := url.Parse(c.URL); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.Errorf("XOLO_DOCUMENTATION_URL must be an http or https URL: %q", c.URL)
	}
	return nil
}

// SiteURL is the URL of the site, empty when the links are not shown.
func (c Documentation) SiteURL() string {
	if !c.Enabled {
		return ""
	}
	return c.URL
}
