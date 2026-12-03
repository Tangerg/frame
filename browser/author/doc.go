// Package author is the protocol between a browser author project and the Go
// application that hosts it during development. It reads the project's built
// artifact, serves its module by release, registers the contracts the project
// generated, and mounts the authenticated Realm commands the project's client
// calls. cmd/framedev and the TypeScript author example share this protocol.
package author
