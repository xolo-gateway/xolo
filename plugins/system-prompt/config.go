package main

import "encoding/json"

type Config struct {
	SystemPrompt string `json:"system_prompt"`
	Append       bool   `json:"append"`
}

func parseConfig(raw string) Config {
	cfg := Config{}
	if raw != "" && raw != "{}" {
		json.Unmarshal([]byte(raw), &cfg) //nolint:errcheck
	}
	return cfg
}

// configSchemaJSON describes Config. The plugin has a page of its own for its
// settings; the schema is for those who write a graph without it.
const configSchemaJSON = `{
  "type": "object",
  "properties": {
    "system_prompt": {
      "type": "string",
      "title": "Prompt système",
      "description": "Texte du prompt système. Vide, le nœud ne change rien."
    },
    "append": {
      "type": "boolean",
      "title": "Ajouter au prompt existant",
      "description": "Vrai : ajoute le texte au prompt système de la requête. Faux : le remplace.",
      "default": false
    }
  }
}`
