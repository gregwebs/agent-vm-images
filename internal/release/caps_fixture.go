//go:build release_fixture

package release

// The fixture build scales only the resource caps so tiny OCI interface tests
// need no standard-size host headroom. Production binaries never carry this
// build tag; the real constants remain the committed contract.
func init() {
	CompressedCap = 8 * 1024 * 1024
	UncompressedCap = 16 * 1024 * 1024
	TARCap = CompressedCap + 64*1024*1024
}
