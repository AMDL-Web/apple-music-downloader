//go:build !windows && !js

package app

func restrictPrivateFileACL(string) error { return nil }
