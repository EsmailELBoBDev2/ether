package localmedia_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// put writes a film into the folder by hand.
func (f *changedFile) put(rel, content string) {
	f.Helper()
	name := filepath.Join(f.root.Path, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		f.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		f.Fatal(err)
	}
	if err := os.Chtimes(name, f.now.Add(-time.Hour), f.now.Add(-time.Hour)); err != nil {
		f.Fatal(err)
	}
}

// known describes a film as Ether has it: its size, "gone", or "" if unknown.
func (f *changedFile) known(rel string) string {
	f.Helper()
	rows, err := f.db.QueryContext(f.Context(), `SELECT size,missing_since,unreadable FROM local_files WHERE relpath=?`, rel)
	if err != nil {
		f.Fatal(err)
	}
	defer rows.Close()
	out := ""
	for rows.Next() {
		var size, missing, unreadable int64
		if err := rows.Scan(&size, &missing, &unreadable); err != nil {
			f.Fatal(err)
		}
		switch out = strconv.FormatInt(size, 10); {
		case missing > 0:
			out = "gone"
		case unreadable > 0:
			out = "unreadable"
		}
	}
	return out
}

func (f *changedFile) want(when, rel, want string) {
	f.Helper()
	if got := f.known(rel); got != want {
		f.Errorf("%s: %s is %q, want %q", when, rel, got, want)
	}
}

// catchUp is what a server does on its own after a start.
func (f *changedFile) catchUp() {
	f.Helper()
	if err := f.runner.Start(f.Context()); err != nil {
		f.Fatal(err)
	}
	<-f.ended
}

func (f *changedFile) poll() {
	f.Helper()
	if _, err := f.runner.PollOnce(f.Context(), strconv.FormatInt(f.root.ID, 10)); err != nil {
		f.Fatal(err)
	}
}

const extraFilm, otherFilm = "Inception (2010)/Inception (2010).mkv", "Heat (1995)/Heat (1995).mkv"

// A film that Radarr doesn't list is found, renewed and removed like one in an
// ordinary folder. The quick scans in between leave it alone.
func TestFilmsRadarrDoesNotList(t *testing.T) {
	f := newChangedFile(t, true)
	f.put(extraFilm, "by hand")
	f.poll()
	f.want("a quick scan", extraFilm, "")
	f.scan()
	f.want("Scan", extraFilm, "7")
	f.want("Scan", changedFilm, strconv.FormatInt(f.size, 10))
	if !strings.Contains(f.log.String(), extraFilm) || !strings.Contains(f.log.String(), "files=1") {
		t.Errorf("the log doesn't name the film: %s", f.log.String())
	}
	f.poll()
	f.want("a quick scan after it", extraFilm, "7")

	f.put(extraFilm, "another file")
	f.scan()
	f.want("a changed file", extraFilm, "12")
	if err := os.RemoveAll(filepath.Join(f.root.Path, "Inception (2010)")); err != nil {
		t.Fatal(err)
	}
	f.scan()
	f.want("a deleted file", extraFilm, "gone")
	f.want("a deleted file", changedFilm, strconv.FormatInt(f.size, 10))
	f.now = f.now.Add(25 * time.Hour)
	f.scan()
	f.want("a day later", extraFilm, "")
}

// Films found by an older version, before Radarr's list was used for the
// folder, don't stay as they were.
func TestFilmsKnownBeforeRadarrListedTheFolder(t *testing.T) {
	f := newChangedFile(t, false)
	f.put(extraFilm, "by hand")
	f.put(otherFilm, "too")
	f.scan()
	f.want("before", extraFilm, "7")
	f.want("before", otherFilm, "3")
	f.managed = true
	f.put(extraFilm, "another file")
	if err := os.RemoveAll(filepath.Join(f.root.Path, "Heat (1995)")); err != nil {
		t.Fatal(err)
	}
	f.start()
	f.catchUp()
	f.want("after the update", extraFilm, "12")
	f.want("after the update", otherFilm, "gone")
}

// A start walks the whole folder at most once a day, and a day without a
// start does so in the quiet hours.
func TestFullWalkOnceADay(t *testing.T) {
	f := newChangedFile(t, true) // its Scan is a full walk
	f.put(extraFilm, "by hand")
	if err := os.Symlink(filepath.Join(f.root.Path, "nothing.mkv"), filepath.Join(f.root.Path, "broken.mkv")); err != nil {
		t.Log("no links here:", err) // one that can't be read must not start the walk again and again
	}
	f.now = f.now.Add(time.Hour)
	f.start()
	f.catchUp()
	f.want("a start an hour later", extraFilm, "")
	f.now = f.now.Add(24 * time.Hour)
	f.start()
	f.catchUp()
	f.want("a start a day later", extraFilm, "7")
	walks := strings.Count(f.log.String(), "doesn't list")
	f.runner.PollAll(f.Context())
	f.start()
	f.catchUp()
	if again := strings.Count(f.log.String(), "doesn't list"); again != walks {
		t.Errorf("%d more full walks on the same day", again-walks)
	}

	f.put(otherFilm, "too")
	f.start()
	f.quiet = false
	f.now = f.now.Add(21 * time.Hour)
	f.catchUp()
	f.want("a busy hour", otherFilm, "")
	f.quiet = true
	f.runner.PollAll(f.Context())
	<-f.ended
	f.want("the quiet hours", otherFilm, "3")
}

// A folder that is gone while Radarr still lists its film: the walk shows the
// film as the quick scans do, and doesn't count it as deleted.
func TestFullWalkKeepsWhatRadarrLists(t *testing.T) {
	f := newChangedFile(t, true)
	f.put(extraFilm, "by hand")
	if err := os.RemoveAll(filepath.Join(f.root.Path, "The Matrix (1999)")); err != nil {
		t.Fatal(err)
	}
	f.poll()
	quick := f.known(changedFilm)
	f.scan()
	f.want("a full walk", changedFilm, quick)
	f.want("a full walk", extraFilm, "7")
	f.poll()
	f.want("a quick scan after it", changedFilm, quick)
}

// Radarr's path can lead to a file under another name than its own. The walk
// meets that file and doesn't add it a second time.
func TestFullWalkDoesNotListAFileTwice(t *testing.T) {
	f := newChangedFile(t, true)
	f.as = "Films/The Matrix.mkv"
	f.scan()
	f.now = f.now.Add(25 * time.Hour)
	f.scan()
	f.want("a full walk", f.as, strconv.FormatInt(f.size, 10))
	f.want("a full walk", changedFilm, "")
}

// A film that Radarr no longer lists stays as long as its file is there.
func TestFullWalkKeepsAFilmThatRadarrDropped(t *testing.T) {
	f := newChangedFile(t, true)
	size := strconv.FormatInt(f.size, 10)
	f.size = 0
	f.scan()
	f.want("a full walk", changedFilm, size)
	f.poll()
	f.want("a quick scan after it", changedFilm, size)
	f.plays("h264")
}
