package rustmaintenance

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	if status := runMain(m); status != 0 {
		os.Exit(status)
	}
	os.Exit(0)
}

func runRow(t *testing.T, name string, body func()) {
	t.Helper()
	testCensus.Register(name)
	body()
	testCensus.Complete(name)
}
