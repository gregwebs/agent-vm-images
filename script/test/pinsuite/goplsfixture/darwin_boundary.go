//go:build !linux

package goplsfixture

// PrepareSecondPass is a no-op where the first pass applies the whole boundary.
func PrepareSecondPass(executables []string) error {
	return nil
}
