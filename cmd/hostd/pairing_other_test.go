//go:build !unix

package main

import "testing"

// assertPrivate is a no-op where file modes are not enforced.
func assertPrivate(*testing.T, string, string) {}
