package doctor

import (
	"os"
	"testing"
)

func TestMissingDockerFailsOnlyTheDockerRuntime(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no docker here
	if os.Getenv("PATH") == "" {
		t.Fatal("setup")
	}
	if got := checkDocker(true).Level; got != Fail {
		t.Fatalf("docker runtime: want fail, got %s", got)
	}
	if got := checkDocker(false).Level; got != Warn {
		t.Fatalf("firecracker runtime: want warn, got %s", got)
	}
}
