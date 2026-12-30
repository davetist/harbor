//go:build harbor_lmdb && (linux || darwin)

package database

import _ "embed"

// The release builder stages exactly one pair for this runner's OS and CPU.
// Signing and copying the runner therefore also covers its offline utilities.

//go:embed dist/mdb_copy
var copyBinary []byte

//go:embed dist/mdb_dump
var dumpBinary []byte

func init() {
	bundle = nativeTools{copyBinary, dumpBinary}
}
