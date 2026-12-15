//go:build !unix

package agentpaths

import "os"

func checkHomeOwner(string, os.FileInfo) error { return nil }
