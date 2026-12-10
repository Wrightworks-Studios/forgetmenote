package gitpack_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"forgetmenote/internal/gitpack"
	"github.com/Wrightworks-Studios/forgetmenote-core/gitobj"
)

func TestEntryHeaderSpellsTypeAndSize(t *testing.T) {
	for _, c := range []struct {
		t    gitpack.Type
		size int
		want []byte
	}{
		{gitpack.Commit, 0, []byte{0x10}},
		{gitpack.Tree, 15, []byte{0x2f}},
		{gitpack.Blob, 16, []byte{0xb0, 0x01}},
		{gitpack.Blob, 2047, []byte{0xbf, 0x7f}},
		{gitpack.Blob, 2048, []byte{0xb0, 0x80, 0x01}},
		{gitpack.Blob, 1<<32 + 5, []byte{0xb5, 0x80, 0x80, 0x80, 0x80, 0x01}},
	} {
		if got := gitpack.EntryHeader(c.t, c.size); !bytes.Equal(got, c.want) {
			t.Errorf("EntryHeader(%d, %d) = %x, want %x", c.t, c.size, got, c.want)
		}
	}
	if gitpack.TypeOf("commit") != gitpack.Commit || gitpack.TypeOf("tree") != gitpack.Tree || gitpack.TypeOf("blob") != gitpack.Blob || gitpack.TypeOf("note") != 0 {
		t.Fatal("entry types")
	}
}

// A pack whose count is filled in at the end is one git index-pack accepts,
// holding each object byte for byte.
func TestFinishedPackIsOneGitAccepts(t *testing.T) {
	repo := t.TempDir()
	git(t, repo, "init", "-q", "--bare")
	blob := []byte(strings.Repeat("A line of a note.\n", 500))
	tree := gitobj.EncodeTree([]gitobj.TreeEntry{{Name: "note.md", Mode: gitobj.ModeFile, ID: gitobj.BlobID(blob)}})
	commit := gitobj.EncodeCommit(gitobj.Commit{Tree: gitobj.HashObject("tree", tree), Author: gitobj.Signature{Name: "A", Email: "a@example.com", When: 1, TZ: "+0000"}, Committer: gitobj.Signature{Name: "A", Email: "a@example.com", When: 1, TZ: "+0000"}, Message: "First\n"})
	f, err := os.Create(filepath.Join(t.TempDir(), "staged"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.Write(gitpack.Header(0))
	var encoder gitpack.Encoder
	objects := []struct {
		kind string
		body []byte
	}{{"blob", blob}, {"tree", tree}, {"commit", commit}, {"blob", nil}}
	for _, o := range objects {
		entry, err := encoder.Entry(gitpack.TypeOf(o.kind), o.body)
		if err != nil {
			t.Fatal(err)
		}
		f.Write(entry)
	}
	if err := gitpack.Finish(f, uint32(len(objects))); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "index-pack", "--stdin", "--strict")
	cmd.Dir, cmd.Stdin = repo, f
	cmd.Env = append(os.Environ(), "GIT_DIR="+repo)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git index-pack: %v\n%s", err, out)
	}
	for _, o := range objects {
		id := gitobj.HashObject(o.kind, o.body).String()
		if got := git(t, repo, "cat-file", o.kind, id); got != string(o.body) {
			t.Fatalf("%s %s read back differently", o.kind, id)
		}
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_DIR="+dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}
