package selfupdate

import (
	"os"
	"path/filepath"
	"testing"
)

// TestReplaceBinary_PutsTheOldOneBack: on Windows the running binary is
// moved aside before the new one is put in its place. When that second step
// failed, the program's path was left empty and the next update could not
// start ("cannot move running binary aside").
func TestReplaceBinary_PutsTheOldOneBack(t *testing.T) {
	dir := t.TempDir()
	current := filepath.Join(dir, "hop-agent.exe")
	if err := os.WriteFile(current, []byte("old"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := replaceBinary(filepath.Join(dir, "no-such-download"), current, true); err == nil {
		t.Fatal("no error for a download that is not there")
	}
	if got, err := os.ReadFile(current); err != nil || string(got) != "old" {
		t.Fatalf("after a failed update the program is %q, %v; want the old one", got, err)
	}

	next := filepath.Join(dir, "download")
	if err := os.WriteFile(next, []byte("new"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := replaceBinary(next, current, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(current); string(got) != "new" {
		t.Fatalf("after an update the program is %q, want the new one", got)
	}
	if got, _ := os.ReadFile(current + ".old"); string(got) != "old" {
		t.Fatalf("the binary moved aside is %q, want the old one", got)
	}
}
