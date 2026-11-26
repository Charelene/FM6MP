// Package saves keeps every player's game saves on the server (carried over from the FH3MP server; title-neutral). A save is what Azimuth
// writes for the game's connected storage: one folder
// per container under data\titles\<title id>\saves\player-1 (FH3 4CE1DFAB: the profile User_<xuid hex>, and Livery_, BaseLivery_, SoulBoundLivery_,
// GarageThumbnail_, Photo_ ... containers), each with numbered revisions; a revision is complete once its "commit" file is there, a text
// marker that names every blob of the revision with its SHA-256 and size. The server stores revisions as they are (blobs are opaque: FH3
// encrypts its profile, FM6 does not; neither is read here) and checks each blob against the marker.
//
// The rule the store enforces is "online progress only from the cloud copy": a client starts a run (BeginRun) before the game reads its
// save, restores the server's copy, and from then on uploads every new revision with that run's number and the revision it built on. Only
// the newest run of an account may write, and only on top of the server's head, so a game that was played without the server (or a second
// game of the same account) can never put its progress into the cloud copy.
package saves

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// MarkerPrefix starts every commit file Azimuth writes; v2 is the only version seen in FH3 saves (61 of 61 revisions on both rigs).
const MarkerPrefix = "Azimuth complete save revision v"

// Blob is one file of a revision as the commit marker names it.
type Blob struct {
	Name string
	SHA  [32]byte
	Size int64
}

// Commit is a parsed commit marker; Raw is the file as written.
type Commit struct {
	Raw     []byte
	Version int
	Blobs   []Blob
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9_.\-]{1,128}$`)

// ValidName tells a container or blob name that is safe as one path element.
func ValidName(s string) bool { return nameRe.MatchString(s) && s != "." && s != ".." }

// MaxBlobs and MaxBlobSize bound what one revision may hold (the largest FH3 revision seen is a photo of about 1.8 MB).
const (
	MaxBlobs    = 64
	MaxBlobSize = 32 << 20
)

// ParseCommit reads a commit marker: "Azimuth complete save revision v2\nblobs N\n" then N lines "<sha256 hex> <size> <name>\n".
func ParseCommit(raw []byte) (*Commit, error) {
	s := string(raw)
	if !strings.HasPrefix(s, MarkerPrefix) {
		return nil, fmt.Errorf("not an Azimuth commit marker")
	}
	if !strings.HasSuffix(s, "\n") {
		return nil, fmt.Errorf("commit marker is cut short")
	}
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	v, err := strconv.Atoi(lines[0][len(MarkerPrefix):])
	if err != nil || v < 1 {
		return nil, fmt.Errorf("commit marker has no version")
	}
	if len(lines) < 2 || !strings.HasPrefix(lines[1], "blobs ") {
		return nil, fmt.Errorf("commit marker has no blob count")
	}
	n, err := strconv.Atoi(lines[1][len("blobs "):])
	if err != nil || n < 0 || n > MaxBlobs || len(lines) != 2+n {
		return nil, fmt.Errorf("commit marker's blob count does not match its lines")
	}
	c := &Commit{Raw: append([]byte(nil), raw...), Version: v}
	seen := map[string]bool{}
	for _, ln := range lines[2:] {
		f := strings.Split(ln, " ")
		if len(f) != 3 || len(f[0]) != 64 {
			return nil, fmt.Errorf("commit marker has an invalid blob line")
		}
		var b Blob
		if _, err := hex.Decode(b.SHA[:], []byte(f[0])); err != nil {
			return nil, fmt.Errorf("commit marker has an invalid hash")
		}
		if b.Size, err = strconv.ParseInt(f[1], 10, 64); err != nil || b.Size < 0 || b.Size > MaxBlobSize {
			return nil, fmt.Errorf("commit marker has an invalid size")
		}
		b.Name = f[2]
		if !ValidName(b.Name) || seen[b.Name] {
			return nil, fmt.Errorf("commit marker has an invalid or repeated blob name")
		}
		seen[b.Name] = true
		c.Blobs = append(c.Blobs, b)
	}
	return c, nil
}

// Same tells two markers apart byte for byte.
func (c *Commit) Same(o *Commit) bool { return o != nil && bytes.Equal(c.Raw, o.Raw) }

// RevisionName is the folder name Azimuth gives a revision: 16 lower-case hex digits.
func RevisionName(rev uint64) string { return fmt.Sprintf("%016x", rev) }

// ParseRevision reads a revision folder name.
func ParseRevision(s string) (uint64, bool) {
	if len(s) != 16 {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 16, 64)
	return v, err == nil
}
