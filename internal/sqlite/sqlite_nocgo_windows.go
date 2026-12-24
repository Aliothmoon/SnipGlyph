//go:build windows && !cgo

// Package sqlite registers no driver when built without cgo, so sql.Open reports it as unknown.
package sqlite
