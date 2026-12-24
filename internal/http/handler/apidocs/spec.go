package apidocs

import _ "embed"

// specYAML is the OpenAPI 3.1 description of Xolo's HTTP API, written by
// hand: the tests keep it in step with the routes the server registers.
//
//go:embed openapi.yaml
var specYAML []byte

// SpecYAML returns the OpenAPI description, in YAML, as written.
func SpecYAML() []byte {
	return specYAML
}
