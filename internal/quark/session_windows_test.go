package quark

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Start a clean process for each step, using a private DPAPI test file and
// synthetic responses. Never consult the installed QPlay profile.
func TestSessionWindowsRestarts(t *testing.T) {
	if os.Getenv("QPLAY_SESSION_TEST_CHILD") == "1" {
		dir, err := os.Getwd()
		if err != nil || filepath.Base(dir) != "synthetic-session" {
			t.Fatal("invalid test directory")
		}
		vault := newSessionVault(dir)
		switch os.Getenv("QPLAY_SESSION_STEP") {
		case "login":
			simulateLogin(t, vault).Close()
		case "restore":
			assertRestored(t, vault, "mock-account-1", "mock-account-2").Close()
		case "logout":
			c := assertRestored(t, vault, "mock-account-2", "mock-account-3")
			if err := c.Logout(); err != nil {
				t.Fatal(err)
			}
			c.Close()
		default:
			t.Fatal("invalid step")
		}
		return
	}
	dir := filepath.Join(t.TempDir(), "synthetic-session")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"login", "restore", "logout"} {
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestSessionWindowsRestarts$")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "QPLAY_SESSION_TEST_CHILD=1", "QPLAY_SESSION_STEP="+step)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", step, err, out)
		}
		t.Log("separate process passed", step)
	}
	if _, err := os.Stat(filepath.Join(dir, "session.dat")); !os.IsNotExist(err) {
		t.Fatal("logout left a stored login")
	}
}
