// Package destreamify holds the files shipped with the binary, so that it
// works without a checkout of the repository.
package destreamify

import _ "embed"

// Compose is docker-compose.yml: slskd set up for destreamify.
//
//go:embed docker-compose.yml
var Compose []byte

// EnvExample is .env.example: the settings Compose reads from .env.
//
//go:embed .env.example
var EnvExample []byte
