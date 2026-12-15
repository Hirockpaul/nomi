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

func TestMissingMke2fsFailsOnlyFirecracker(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := os.Stat("/usr/sbin/mke2fs"); err == nil {
		t.Skip("mke2fs is installed in a system sbin directory")
	}
	if got := checkMke2fs(true).Level; got != Fail {
		t.Fatalf("firecracker runtime: want fail, got %s", got)
	}
	if got := checkMke2fs(false).Level; got != Warn {
		t.Fatalf("docker runtime: want warn, got %s", got)
	}
}
