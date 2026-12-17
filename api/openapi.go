// Package api embeds the OpenAPI description of the REST API.
package api

import _ "embed"

//go:embed openapi.yaml
var OpenAPI []byte
