package master

import (
	"encoding/gob"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"weaveftpd/internal/metrics"
	"weaveftpd/internal/plugin"
)

func TestVFSListDirectoryUsesDirectChildren(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/site/MP3", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/site/MP3/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/site/MP3/release/file1.rar", VFSFile{Size: 123, Seen: true})
	vfs.AddFile("/site/MP3/release/Sample", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/site/MP3/release/Sample/sample.mkv", VFSFile{Size: 456, Seen: true})

	children := vfs.ListDirectory("/site/MP3/release")
	if len(children) != 2 {
		t.Fatalf("expected 2 direct children, got %d", len(children))
	}

	got := map[string]bool{}
	for _, child := range children {
		got[child.Path] = true
	}
	if !got["/site/MP3/release/file1.rar"] {
		t.Fatalf("expected file child to be listed")
	}
	if !got["/site/MP3/release/Sample"] {
		t.Fatalf("expected sample dir child to be listed")
	}
	if got["/site/MP3/release/Sample/sample.mkv"] {
		t.Fatalf("did not expect nested sample file to be listed")
	}
}

func TestVFSRenameAndDeleteKeepChildrenIndexInSync(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/site/GAMES/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/site/GAMES/release/file1.r00", VFSFile{Size: 1, Seen: true})
	vfs.AddFile("/site/GAMES/release/file1.r01", VFSFile{Size: 1, Seen: true})

	vfs.RenameFile("/site/GAMES/release", "/site/GAMES/renamed")

	children := vfs.ListDirectory("/site/GAMES/renamed")
	if len(children) != 2 {
		t.Fatalf("expected 2 direct children after rename, got %d", len(children))
	}
	for _, child := range children {
		if !strings.HasPrefix(child.Path, "/site/GAMES/renamed") {
			t.Fatalf("expected renamed child path, got %s", child.Path)
		}
	}

	vfs.DeleteFile("/site/GAMES/renamed/file1.r00")
	children = vfs.ListDirectory("/site/GAMES/renamed")
	if len(children) != 1 {
		t.Fatalf("expected 1 child after delete, got %d", len(children))
	}
	if children[0].Path != "/site/GAMES/renamed/file1.r01" {
		t.Fatalf("expected remaining child to be file1.r01, got %s", children[0].Path)
	}
}

func TestVFSRaceStatsUseCachedDirectChildren(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/site/FLAC/release", VFSFile{IsDir: true, Seen: true})
	vfs.SetSFVData("/site/FLAC/release", "release.sfv", map[string]uint32{
		"01-track.flac": 1,
		"02-track.flac": 2,
		"03-track.flac": 3,
	})

	vfs.AddFile("/site/FLAC/release/01-track.flac", VFSFile{
		Size:     100,
		Seen:     true,
		Owner:    "steel",
		Group:    "Admin",
		XferTime: 1000,
	})
	vfs.AddFile("/site/FLAC/release/02-track.flac", VFSFile{
		Size:     200,
		Seen:     true,
		Owner:    "steel",
		Group:    "Admin",
		XferTime: 2000,
	})
	vfs.AddFile("/site/FLAC/release/Sample", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/site/FLAC/release/Sample/sample.flac", VFSFile{
		Size:     999,
		Seen:     true,
		Owner:    "other",
		Group:    "Other",
		XferTime: 500,
	})

	users, groups, totalBytes, present, total := vfs.GetRaceStats("/site/FLAC/release")
	if total != 3 {
		t.Fatalf("expected total 3, got %d", total)
	}
	if present != 2 {
		t.Fatalf("expected present 2, got %d", present)
	}
	if totalBytes != 300 {
		t.Fatalf("expected total bytes 300, got %d", totalBytes)
	}
	if len(users) != 1 {
		t.Fatalf("expected 1 user, got %d", len(users))
	}
	if users[0].Name != "steel" {
		t.Fatalf("expected uploader steel, got %s", users[0].Name)
	}
	if users[0].Files != 2 {
		t.Fatalf("expected 2 files for steel, got %d", users[0].Files)
	}
	if users[0].DurationMs != 3000 {
		t.Fatalf("expected duration 3000ms, got %d", users[0].DurationMs)
	}
	if users[0].Speed != 150 {
		t.Fatalf("expected aggregate user speed 150 bytes/s, got %f", users[0].Speed)
	}
	if users[0].Percent != 66 {
		t.Fatalf("expected 66 percent, got %d", users[0].Percent)
	}
	if len(groups) != 1 || groups[0].Name != "Admin" {
		t.Fatalf("expected Admin group stats, got %+v", groups)
	}
	if groups[0].Speed != 150 {
		t.Fatalf("expected aggregate group speed 150 bytes/s, got %f", groups[0].Speed)
	}
}

func TestVFSScrubReleaseRaceMetadataKeepsCompletenessButHidesRacers(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/GAMES/release", VFSFile{IsDir: true, Seen: true, Owner: "racer", Group: "iND"})
	vfs.SetSFVData("/GAMES/release", "release.sfv", map[string]uint32{"file.r00": 0x1234})
	vfs.AddFile("/GAMES/release/file.r00", VFSFile{
		Size:     100,
		Seen:     true,
		Owner:    "racer",
		Group:    "iND",
		XferTime: 1000,
		Checksum: 0x1234,
	})

	users, _, _, present, total := vfs.GetRaceStats("/GAMES/release")
	if len(users) != 1 || present != 1 || total != 1 {
		t.Fatalf("expected visible race stats before scrub, users=%d present=%d total=%d", len(users), present, total)
	}

	vfs.ScrubReleaseRaceMetadata("/GAMES/release", "PRE", "PRE")

	users, groups, totalBytes, present, total := vfs.GetRaceStats("/GAMES/release")
	if len(users) != 0 || len(groups) != 0 {
		t.Fatalf("expected scrubbed race stats to hide users/groups, users=%v groups=%v", users, groups)
	}
	if present != 1 || total != 1 || totalBytes != 100 {
		t.Fatalf("expected completeness to survive scrub, present=%d total=%d bytes=%d", present, total, totalBytes)
	}
	dir := vfs.GetFile("/GAMES/release")
	file := vfs.GetFile("/GAMES/release/file.r00")
	if dir.Owner != "PRE" || dir.Group != "PRE" || file.Owner != "PRE" || file.Group != "PRE" {
		t.Fatalf("expected owner/group PRE/PRE after scrub, dir=%s/%s file=%s/%s", dir.Owner, dir.Group, file.Owner, file.Group)
	}
	if file.XferTime != 0 {
		t.Fatalf("expected transfer time to be cleared, got %d", file.XferTime)
	}
}

func TestVFSRaceStatsRefreshAfterDelete(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/site/MP3/release", VFSFile{IsDir: true, Seen: true})
	vfs.SetSFVData("/site/MP3/release", "release.sfv", map[string]uint32{
		"01-track.mp3": 1,
		"02-track.mp3": 2,
	})
	vfs.AddFile("/site/MP3/release/01-track.mp3", VFSFile{
		Size:     100,
		Seen:     true,
		Owner:    "n0pe",
		Group:    "Admin",
		XferTime: 1000,
	})
	vfs.AddFile("/site/MP3/release/02-track.mp3", VFSFile{
		Size:     200,
		Seen:     true,
		Owner:    "n0pe",
		Group:    "Admin",
		XferTime: 1000,
	})

	_, _, _, present, total := vfs.GetRaceStats("/site/MP3/release")
	if present != 2 || total != 2 {
		t.Fatalf("expected full race state before delete, got present=%d total=%d", present, total)
	}

	vfs.DeleteFile("/site/MP3/release/02-track.mp3")

	users, _, totalBytes, present, total := vfs.GetRaceStats("/site/MP3/release")
	if present != 1 || total != 2 {
		t.Fatalf("expected partial race state after delete, got present=%d total=%d", present, total)
	}
	if totalBytes != 100 {
		t.Fatalf("expected total bytes 100 after delete, got %d", totalBytes)
	}
	if len(users) != 1 || users[0].Files != 1 {
		t.Fatalf("expected one surviving user/file after delete, got %+v", users)
	}
}

func TestVFSRaceStatsIgnoreChecksumMismatches(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/site/X265/release", VFSFile{IsDir: true, Seen: true})
	vfs.SetSFVData("/site/X265/release", "release.sfv", map[string]uint32{
		"good.r00": 1,
		"bad.r01":  2,
	})
	vfs.AddFile("/site/X265/release/good.r00", VFSFile{
		Size:     100,
		Seen:     true,
		Owner:    "n0pe",
		Group:    "Admin",
		XferTime: 1000,
		Checksum: 1,
	})
	vfs.AddFile("/site/X265/release/bad.r01", VFSFile{
		Size:     200,
		Seen:     true,
		Owner:    "n0pe",
		Group:    "Admin",
		XferTime: 1000,
		Checksum: 999,
	})

	users, groups, totalBytes, present, total := vfs.GetRaceStats("/site/X265/release")
	if total != 2 || present != 1 {
		t.Fatalf("expected only checksum-valid file to count, got present=%d total=%d", present, total)
	}
	if totalBytes != 100 {
		t.Fatalf("expected only good file bytes to count, got %d", totalBytes)
	}
	if len(users) != 1 || users[0].Files != 1 {
		t.Fatalf("expected one valid user file, got %+v", users)
	}
	if len(groups) != 1 || groups[0].Files != 1 {
		t.Fatalf("expected one valid group file, got %+v", groups)
	}

	verified := vfs.GetVerifiedSFVPresentFiles("/site/X265/release")
	if len(verified) != 1 || !verified["good.r00"] || verified["bad.r01"] {
		t.Fatalf("expected only checksum-valid file in verified set, got %+v", verified)
	}
}

func TestVFSDeleteDirRemovesSubtreeAndMetadataWithoutRebuild(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/site/TV/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/site/TV/release/file1.r00", VFSFile{Size: 100, Seen: true})
	vfs.AddFile("/site/TV/release/Sample", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/site/TV/release/Sample/sample.mkv", VFSFile{Size: 200, Seen: true})
	vfs.SetSFVData("/site/TV/release", "release.sfv", map[string]uint32{"file1.r00": 1})
	vfs.CacheZipExpectedParts("/site/TV/release", 10, 0x1234)

	vfs.DeleteFile("/site/TV/release")

	if got := vfs.GetFile("/site/TV/release"); got != nil {
		t.Fatalf("expected deleted release dir to be gone, got %+v", got)
	}
	if got := vfs.GetFile("/site/TV/release/file1.r00"); got != nil {
		t.Fatalf("expected deleted release file to be gone, got %+v", got)
	}
	if got := vfs.GetFile("/site/TV/release/Sample/sample.mkv"); got != nil {
		t.Fatalf("expected deleted nested sample file to be gone, got %+v", got)
	}
	if got := vfs.GetSFVData("/site/TV/release"); got != nil {
		t.Fatalf("expected deleted release sfv metadata to be gone, got %+v", got)
	}
	if expected, ok := vfs.GetZipExpectedParts("/site/TV/release"); ok {
		t.Fatalf("expected deleted release zip metadata to be gone, got expected=%d", expected)
	}
	children := vfs.ListDirectory("/site/TV")
	if len(children) != 0 {
		t.Fatalf("expected parent directory to have no children after delete, got %d", len(children))
	}
}

func TestVFSDeleteSFVClearsParentSFVMetadata(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/X265/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/X265/release/release.sfv", VFSFile{Seen: true, Size: 10})
	vfs.SetSFVData("/X265/release", "release.sfv", map[string]uint32{"file.r00": 1})

	vfs.DeleteFile("/X265/release/release.sfv")

	meta := vfs.GetSFVData("/X265/release")
	if meta != nil {
		t.Fatalf("expected sfv metadata to be removed after deleting sfv, got %+v", meta)
	}
}

func TestVFSRenameSFVAwayClearsParentSFVMetadata(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/X264/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/X264/release/release.sfv", VFSFile{Seen: true, Size: 10})
	vfs.SetSFVData("/X264/release", "release.sfv", map[string]uint32{"file.r00": 1})

	vfs.RenameFile("/X264/release/release.sfv", "/X264/release/release.txt")

	meta := vfs.GetSFVData("/X264/release")
	if meta != nil {
		t.Fatalf("expected sfv metadata to be removed after renaming sfv away, got %+v", meta)
	}
}

func TestVFSDeleteNonActiveSFVPreservesParentSFVMetadata(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/X265/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/X265/release/release.sfv", VFSFile{Seen: true, Size: 10})
	vfs.AddFile("/X265/release/old.sfv", VFSFile{Seen: true, Size: 10})
	vfs.SetSFVData("/X265/release", "release.sfv", map[string]uint32{"file.r00": 1})

	before := vfs.GetSFVData("/X265/release")
	if before == nil {
		t.Fatalf("expected sfv metadata before delete")
	}

	vfs.DeleteFile("/X265/release/old.sfv")

	after := vfs.GetSFVData("/X265/release")
	if after == nil {
		t.Fatalf("expected sfv metadata to survive deleting non-active sfv")
	}
	if after.SFVName != before.SFVName {
		t.Fatalf("expected SFVName unchanged, got %q want %q", after.SFVName, before.SFVName)
	}
	if len(after.SFVEntries) != len(before.SFVEntries) {
		t.Fatalf("expected SFVEntries unchanged, got %+v want %+v", after.SFVEntries, before.SFVEntries)
	}
	for k, v := range before.SFVEntries {
		if after.SFVEntries[k] != v {
			t.Fatalf("expected SFVEntries[%s]=%d, got %d", k, v, after.SFVEntries[k])
		}
	}
}

func TestVFSRenameActiveSFVInPlacePreservesMetadataAndRaceStats(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/X265/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/X265/release/release.sfv", VFSFile{Seen: true, Size: 10})
	vfs.AddFile("/X265/release/file.r00", VFSFile{Seen: true, Size: 100, Checksum: 1})
	vfs.SetSFVData("/X265/release", "release.sfv", map[string]uint32{"file.r00": 1})

	before := vfs.GetSFVData("/X265/release")
	if before == nil {
		t.Fatalf("expected sfv metadata before rename")
	}
	_, _, beforeBytes, beforePresent, beforeTotal := vfs.GetRaceStats("/X265/release")
	if beforePresent != 1 || beforeTotal != 1 || beforeBytes != 100 {
		t.Fatalf("expected present=1 total=1 bytes=100 before rename, got present=%d total=%d bytes=%d", beforePresent, beforeTotal, beforeBytes)
	}

	vfs.RenameFile("/X265/release/release.sfv", "/X265/release/release2.sfv")

	after := vfs.GetSFVData("/X265/release")
	if after == nil {
		t.Fatalf("expected sfv metadata to survive in-place rename of active sfv")
	}
	if after.SFVName != "release2.sfv" {
		t.Fatalf("expected SFVName updated to release2.sfv, got %q", after.SFVName)
	}
	if len(after.SFVEntries) != len(before.SFVEntries) {
		t.Fatalf("expected SFVEntries unchanged, got %+v want %+v", after.SFVEntries, before.SFVEntries)
	}
	for k, v := range before.SFVEntries {
		if after.SFVEntries[k] != v {
			t.Fatalf("expected SFVEntries[%s]=%d, got %d", k, v, after.SFVEntries[k])
		}
	}

	_, _, afterBytes, afterPresent, afterTotal := vfs.GetRaceStats("/X265/release")
	if afterPresent != beforePresent || afterTotal != beforeTotal || afterBytes != beforeBytes {
		t.Fatalf("expected race stats unchanged after rename, got present=%d total=%d bytes=%d want present=%d total=%d bytes=%d",
			afterPresent, afterTotal, afterBytes, beforePresent, beforeTotal, beforeBytes)
	}
}

func TestVFSRenameNonActiveSFVLeavesActiveMetadataUntouched(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/X265/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/X265/release/release.sfv", VFSFile{Seen: true, Size: 10})
	vfs.AddFile("/X265/release/old.sfv", VFSFile{Seen: true, Size: 10})
	vfs.SetSFVData("/X265/release", "release.sfv", map[string]uint32{"file.r00": 1})

	before := vfs.GetSFVData("/X265/release")
	if before == nil {
		t.Fatalf("expected sfv metadata before rename")
	}

	vfs.RenameFile("/X265/release/old.sfv", "/X265/release/older.sfv")

	after := vfs.GetSFVData("/X265/release")
	if after == nil {
		t.Fatalf("expected sfv metadata to survive renaming non-active sfv")
	}
	if after.SFVName != before.SFVName {
		t.Fatalf("expected SFVName unchanged, got %q want %q", after.SFVName, before.SFVName)
	}
	if len(after.SFVEntries) != len(before.SFVEntries) {
		t.Fatalf("expected SFVEntries unchanged, got %+v want %+v", after.SFVEntries, before.SFVEntries)
	}
	for k, v := range before.SFVEntries {
		if after.SFVEntries[k] != v {
			t.Fatalf("expected SFVEntries[%s]=%d, got %d", k, v, after.SFVEntries[k])
		}
	}
}

func TestVFSPurgeMissingChildrenRemovesGhostFilesForScannedDir(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/X265", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/X265/release", VFSFile{IsDir: true, Seen: true, SlaveName: "LOCAL"})
	vfs.AddFile("/X265/release/wou.r00", VFSFile{Size: 100, Seen: true, SlaveName: "LOCAL"})
	vfs.AddFile("/X265/release/wou.r01", VFSFile{Size: 100, Seen: true, SlaveName: "LOCAL"})
	vfs.AddFile("/X265/release/Sample", VFSFile{IsDir: true, Seen: true, SlaveName: "LOCAL"})
	vfs.AddFile("/X265/release/Sample/sample.mkv", VFSFile{Size: 200, Seen: true, SlaveName: "LOCAL"})

	// Simulate a remerge batch for /X265/release where only wou.r00 and Sample still exist.
	vfs.AddFile("/X265/release/wou.r00", VFSFile{Size: 100, Seen: true, SlaveName: "LOCAL"})
	vfs.AddFile("/X265/release/Sample", VFSFile{IsDir: true, Seen: true, SlaveName: "LOCAL"})
	vfs.PurgeMissingChildren("LOCAL", "/X265/release", map[string]struct{}{
		"/X265/release/wou.r00": {},
		"/X265/release/Sample":  {},
	}, nil)

	if got := vfs.GetFile("/X265/release/wou.r01"); got != nil {
		t.Fatalf("expected stale direct child file to be purged, got %+v", got)
	}
	if got := vfs.GetFile("/X265/release/Sample"); got == nil {
		t.Fatalf("expected surviving direct child dir to remain")
	}
	if got := vfs.GetFile("/X265/release/Sample/sample.mkv"); got == nil {
		t.Fatalf("expected nested child to remain until its own directory batch is remerged")
	}
	children := vfs.ListDirectory("/X265/release")
	if len(children) != 2 {
		t.Fatalf("expected 2 direct children after purge, got %d", len(children))
	}
}

func TestVFSPurgeMissingChildrenKeepsProtectedSubtree(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/ARCHiVE", VFSFile{IsDir: true, Seen: true, SlaveName: "LOCAL"})
	vfs.AddFile("/ARCHiVE/release", VFSFile{IsDir: true, Seen: true, SlaveName: "LOCAL"})
	vfs.AddFile("/X265", VFSFile{IsDir: true, Seen: true, SlaveName: "LOCAL"})

	vfs.PurgeMissingChildren("LOCAL", "/", map[string]struct{}{
		"/X265": {},
	}, []string{"/ARCHiVE"})

	if got := vfs.GetFile("/ARCHiVE"); got == nil {
		t.Fatalf("expected protected archive mount to remain")
	}
	if got := vfs.GetFile("/ARCHiVE/release"); got == nil {
		t.Fatalf("expected protected archive subtree to remain")
	}
}

func TestVFSPurgeUnseenKeepsRecentUnseenUpload(t *testing.T) {
	vfs := NewVirtualFileSystem()
	now := time.Now().Unix()
	vfs.AddFile("/X265", VFSFile{IsDir: true, Seen: true, SlaveName: "LOCAL"})
	vfs.AddFile("/X265/recent.sfv", VFSFile{
		Size:         100,
		Seen:         false,
		SlaveName:    "LOCAL",
		LastModified: now - 10,
	})
	vfs.AddFile("/X265/old.r00", VFSFile{
		Size:         100,
		Seen:         false,
		SlaveName:    "LOCAL",
		LastModified: now - remergePurgeRecencyGraceSec - 1,
	})

	vfs.PurgeUnseen("LOCAL")

	if got := vfs.GetFile("/X265/recent.sfv"); got == nil {
		t.Fatalf("expected recent unseen upload to survive full purge")
	}
	if got := vfs.GetFile("/X265/old.r00"); got != nil {
		t.Fatalf("expected old unseen ghost to be purged, got %+v", got)
	}
}

func TestVFSChmodReportsMissingPath(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/X265/release/file.r00", VFSFile{Size: 100, Seen: true, Mode: 0644})

	if !vfs.Chmod("/X265/release/file.r00", 0755) {
		t.Fatalf("expected Chmod on an existing path to succeed")
	}
	if got := vfs.GetFile("/X265/release/file.r00"); got == nil || got.Mode != 0755 {
		t.Fatalf("expected mode to be updated, got %+v", got)
	}

	if vfs.Chmod("/X265/release/does-not-exist", 0755) {
		t.Fatalf("expected Chmod on a missing path to report failure instead of silently succeeding")
	}
}

func TestVFSAddFileCannotReplaceRootWithNonDir(t *testing.T) {
	vfs := NewVirtualFileSystem()

	vfs.AddFile("/", VFSFile{IsDir: false, IsSymlink: true, LinkTarget: "/elsewhere", Size: 100})

	root := vfs.GetFile("/")
	if root == nil || !root.IsDir || root.IsSymlink || root.LinkTarget != "" {
		t.Fatalf("expected root to remain a plain directory regardless of SetProtectedDirs ordering, got %+v", root)
	}
}

func TestVFSPurgeUnseenSparesImplicitlyCreatedParentDir(t *testing.T) {
	vfs := NewVirtualFileSystem()

	// AddFile implicitly creates /X265, /X265/release and /X265/release/deep
	// via ensureParentDirsLocked, all owned by LOCAL.
	vfs.AddFile("/X265/release/deep/file.r00", VFSFile{Size: 100, Seen: true, SlaveName: "LOCAL"})

	implicit := vfs.GetFile("/X265/release/deep")
	if implicit == nil || implicit.LastModified <= 0 {
		t.Fatalf("expected implicitly created parent dir to be stamped with a positive LastModified, got %+v", implicit)
	}

	// Simulate a remerge pass that hasn't seen this slave's dirs again yet.
	vfs.MarkAllUnseen("LOCAL")
	vfs.PurgeUnseen("LOCAL")

	if got := vfs.GetFile("/X265/release/deep"); got == nil {
		t.Fatalf("expected freshly implicit-created dir to be spared by the purge recency grace")
	}
}

func TestVFSPurgeUnseenSubtreeKeepsRecentUnseenUpload(t *testing.T) {
	vfs := NewVirtualFileSystem()
	now := time.Now().Unix()
	vfs.AddFile("/TV-1080P", VFSFile{IsDir: true, Seen: true, SlaveName: "LOCAL"})
	vfs.AddFile("/TV-1080P/release", VFSFile{IsDir: true, Seen: true, SlaveName: "LOCAL"})
	vfs.AddFile("/TV-1080P/release/recent.sfv", VFSFile{
		Size:         100,
		Seen:         false,
		SlaveName:    "LOCAL",
		LastModified: now - 10,
	})
	vfs.AddFile("/TV-1080P/release/old.r00", VFSFile{
		Size:         100,
		Seen:         false,
		SlaveName:    "LOCAL",
		LastModified: now - remergePurgeRecencyGraceSec - 1,
	})

	vfs.PurgeUnseenSubtree("LOCAL", "/TV-1080P")

	if got := vfs.GetFile("/TV-1080P/release/recent.sfv"); got == nil {
		t.Fatalf("expected recent unseen upload to survive subtree purge")
	}
	if got := vfs.GetFile("/TV-1080P/release/old.r00"); got != nil {
		t.Fatalf("expected old unseen ghost to be purged from subtree, got %+v", got)
	}
}

func TestVFSScopedRemergePurgesUnseenSubtreeOnly(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/TV-1080P", VFSFile{IsDir: true, Seen: true, SlaveName: "LOCAL"})
	vfs.AddFile("/TV-1080P/old", VFSFile{IsDir: true, Seen: true, SlaveName: "LOCAL"})
	vfs.AddFile("/TV-1080P/old/file.r00", VFSFile{Size: 100, Seen: true, SlaveName: "LOCAL"})
	vfs.AddFile("/TV-1080P/keep", VFSFile{IsDir: true, Seen: true, SlaveName: "LOCAL"})
	vfs.AddFile("/X265/other", VFSFile{IsDir: true, Seen: true, SlaveName: "LOCAL"})

	vfs.MarkSubtreeUnseen("LOCAL", "/TV-1080P")
	vfs.AddFile("/TV-1080P/keep", VFSFile{IsDir: true, Seen: true, SlaveName: "LOCAL"})
	vfs.PurgeUnseenSubtree("LOCAL", "/TV-1080P")

	if got := vfs.GetFile("/TV-1080P/old"); got != nil {
		t.Fatalf("expected scoped ghost dir to be purged, got %+v", got)
	}
	if got := vfs.GetFile("/TV-1080P/old/file.r00"); got != nil {
		t.Fatalf("expected scoped ghost file to be purged, got %+v", got)
	}
	if got := vfs.GetFile("/TV-1080P/keep"); got == nil {
		t.Fatalf("expected re-seen scoped dir to remain")
	}
	if got := vfs.GetFile("/X265/other"); got == nil {
		t.Fatalf("expected unrelated dir outside scoped path to remain")
	}
}

func TestParentDirModTimeBubblesOnChanges(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/site", VFSFile{IsDir: true, Seen: true, LastModified: 1})
	vfs.AddFile("/site/MP3", VFSFile{IsDir: true, Seen: true, LastModified: 1})
	vfs.AddFile("/site/MP3/release", VFSFile{IsDir: true, Seen: true, LastModified: 1})

	beforeSection := vfs.GetFile("/site/MP3").LastModified
	beforeRelease := vfs.GetFile("/site/MP3/release").LastModified

	time.Sleep(1100 * time.Millisecond)
	vfs.AddFile("/site/MP3/release/01-track.mp3", VFSFile{Size: 123, Seen: true})

	afterSection := vfs.GetFile("/site/MP3").LastModified
	afterRelease := vfs.GetFile("/site/MP3/release").LastModified
	if afterSection <= beforeSection {
		t.Fatalf("expected section modtime to increase, got %d <= %d", afterSection, beforeSection)
	}
	if afterRelease <= beforeRelease {
		t.Fatalf("expected release modtime to increase, got %d <= %d", afterRelease, beforeRelease)
	}

	time.Sleep(1100 * time.Millisecond)
	deleteBefore := vfs.GetFile("/site/MP3/release").LastModified
	vfs.DeleteFile("/site/MP3/release/01-track.mp3")
	deleteAfter := vfs.GetFile("/site/MP3/release").LastModified
	if deleteAfter <= deleteBefore {
		t.Fatalf("expected delete to bump release modtime, got %d <= %d", deleteAfter, deleteBefore)
	}
}

func TestVFSAddFilePreservesRemergeDirectoryModTimes(t *testing.T) {
	vfs := NewVirtualFileSystem()

	vfs.AddFile("/0DAY", VFSFile{IsDir: true, Seen: true, LastModified: 100})
	vfs.AddFile("/0DAY/2026-04-27", VFSFile{IsDir: true, Seen: true, LastModified: 200})
	vfs.AddFile("/0DAY/2026-04-27/Release-GRP", VFSFile{IsDir: true, Seen: true, LastModified: 300})
	vfs.AddFile("/0DAY/2026-04-27/Release-GRP/file.r00", VFSFile{Seen: true, Size: 123, LastModified: 250})

	if got := vfs.GetFile("/0DAY").LastModified; got != 300 {
		t.Fatalf("expected section modtime to keep newest seen child 300, got %d", got)
	}
	if got := vfs.GetFile("/0DAY/2026-04-27").LastModified; got != 300 {
		t.Fatalf("expected dated dir modtime to stay 300, got %d", got)
	}
	if got := vfs.GetFile("/0DAY/2026-04-27/Release-GRP").LastModified; got != 300 {
		t.Fatalf("expected release dir modtime to stay 300, got %d", got)
	}
}

func TestVFSRelocateFileMovesOwnership(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/0DAY/2026-04-26/release", VFSFile{IsDir: true, Seen: true, SlaveName: "SLAVE1"})
	vfs.AddFile("/0DAY/2026-04-26/release/file1.zip", VFSFile{Seen: true, SlaveName: "SLAVE1", Size: 100})
	vfs.SetSFVData("/0DAY/2026-04-26/release", "release.sfv", map[string]uint32{"file1.zip": 1})

	vfs.RelocateFile("/0DAY/2026-04-26/release", "/ARCHiVE/0DAY/release", "SLAVE2")

	if vfs.GetFile("/0DAY/2026-04-26/release") != nil {
		t.Fatalf("expected source path to be gone after relocate")
	}
	dst := vfs.GetFile("/ARCHiVE/0DAY/release")
	if dst == nil || dst.SlaveName != "SLAVE2" {
		t.Fatalf("expected relocated dir on SLAVE2, got %+v", dst)
	}
	child := vfs.GetFile("/ARCHiVE/0DAY/release/file1.zip")
	if child == nil || child.SlaveName != "SLAVE2" {
		t.Fatalf("expected relocated child on SLAVE2, got %+v", child)
	}
	if meta := vfs.GetSFVData("/ARCHiVE/0DAY/release"); meta == nil || meta.SFVEntries["file1.zip"] != 1 {
		t.Fatalf("expected sfv metadata to move with relocate")
	}
}

func TestRelocateFileIfUnchangedSucceedsWhenSnapshotMatchesCurrent(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/0DAY/release", VFSFile{IsDir: true, Seen: true, SlaveName: "SLAVE1"})
	vfs.AddFile("/0DAY/release/file1.zip", VFSFile{Seen: true, SlaveName: "SLAVE1", Size: 100})
	snapshot := vfs.GetFile("/0DAY/release")

	if !vfs.RelocateFileIfUnchanged("/0DAY/release", "/ARCHiVE/0DAY/release", "SLAVE2", snapshot) {
		t.Fatalf("expected relocate to succeed when snapshot matches current entry")
	}
	if vfs.GetFile("/0DAY/release") != nil {
		t.Fatalf("expected source path to be gone after relocate")
	}
	dst := vfs.GetFile("/ARCHiVE/0DAY/release")
	if dst == nil || dst.SlaveName != "SLAVE2" {
		t.Fatalf("expected relocated dir on SLAVE2, got %+v", dst)
	}
}

func TestRelocateFileIfUnchangedRejectsStaleSnapshot(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/0DAY/release", VFSFile{IsDir: true, Seen: true, SlaveName: "SLAVE1"})
	snapshot := vfs.GetFile("/0DAY/release")

	// Simulate a remerge re-adding the dir under different ownership while a
	// cross-slave copy was in flight - per COW this produces a new pointer.
	vfs.AddFile("/0DAY/release", VFSFile{IsDir: true, Seen: true, SlaveName: "SLAVE3"})

	if vfs.RelocateFileIfUnchanged("/0DAY/release", "/ARCHiVE/0DAY/release", "SLAVE2", snapshot) {
		t.Fatalf("expected relocate to be rejected when the entry changed since snapshot")
	}
	if got := vfs.GetFile("/0DAY/release"); got == nil || got.SlaveName != "SLAVE3" {
		t.Fatalf("expected source path to remain untouched at its latest state, got %+v", got)
	}
	if vfs.GetFile("/ARCHiVE/0DAY/release") != nil {
		t.Fatalf("expected no relocation to have happened")
	}
}

func TestVFSClearSlaveKeepsOtherSlaveDescendantsReachable(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/MIXED/release", VFSFile{IsDir: true, Seen: true, SlaveName: "SLAVE1"})
	vfs.AddFile("/MIXED/release/other.r00", VFSFile{Seen: true, Size: 100, SlaveName: "SLAVE2"})
	vfs.AddFile("/MIXED/release/gone.r01", VFSFile{Seen: true, Size: 100, SlaveName: "SLAVE1"})

	vfs.ClearSlave("SLAVE1")

	if got := vfs.GetFile("/MIXED/release/gone.r01"); got != nil {
		t.Fatalf("expected SLAVE1 file to be removed, got %+v", got)
	}
	if got := vfs.GetFile("/MIXED/release/other.r00"); got == nil {
		t.Fatalf("expected SLAVE2 descendant to remain")
	}
	if got := vfs.GetFile("/MIXED/release"); got == nil || !got.IsDir || got.SlaveName != "SLAVE2" {
		t.Fatalf("expected parent dir to be repaired for SLAVE2 child, got %+v", got)
	}
	children := vfs.ListDirectory("/MIXED/release")
	if len(children) != 1 || children[0].Path != "/MIXED/release/other.r00" {
		t.Fatalf("expected surviving child to remain indexed, got %+v", children)
	}
}

func TestSetProtectedDirsPrunesStaleUnownedRootDirs(t *testing.T) {
	vfs := NewVirtualFileSystem()

	vfs.files["/X264"] = &VFSFile{Path: "/X264", IsDir: true, Seen: true, SlaveName: "", LastModified: 100}
	vfs.files["/X265"] = &VFSFile{Path: "/X265", IsDir: true, Seen: true, SlaveName: "", LastModified: 100}

	vfs.SetProtectedDirs([]string{"/X265"})

	if stale := vfs.GetFile("/X264"); stale != nil {
		t.Fatalf("expected stale unconfigured root dir /X264 to be purged, got %+v", stale)
	}
	kept := vfs.GetFile("/X265")
	if kept == nil {
		t.Fatalf("expected configured protected dir /X265 to remain")
	}
	if kept.SlaveName != "" {
		t.Fatalf("expected protected dir /X265 to be detached from slave ownership, got %+v", kept)
	}
}

func TestSetHiddenPathsPrunesAndHidesSubtrees(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/ARCHiVE", VFSFile{Path: "/ARCHiVE", IsDir: true, Seen: true})
	vfs.AddFile("/ARCHiVE/_incoming", VFSFile{Path: "/ARCHiVE/_incoming", IsDir: true, Seen: true})
	vfs.AddFile("/ARCHiVE/_incoming/release", VFSFile{Path: "/ARCHiVE/_incoming/release", IsDir: true, Seen: true})
	vfs.AddFile("/ARCHiVE/visible", VFSFile{Path: "/ARCHiVE/visible", IsDir: true, Seen: true})

	vfs.SetHiddenPaths([]string{"/ARCHiVE/_incoming"})

	if got := vfs.GetFile("/ARCHiVE/_incoming"); got != nil {
		t.Fatalf("expected hidden path to be absent from VFS, got %+v", got)
	}
	if got := vfs.GetFile("/ARCHiVE/_incoming/release"); got != nil {
		t.Fatalf("expected hidden subtree path to be absent from VFS, got %+v", got)
	}

	children := vfs.ListDirectory("/ARCHiVE")
	if len(children) != 1 || children[0].Path != "/ARCHiVE/visible" {
		t.Fatalf("expected only visible child after hide, got %+v", children)
	}
}

func TestSetExcludePathsPrunesAndSkipsSubtrees(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/ARCHiVE", VFSFile{Path: "/ARCHiVE", IsDir: true, Seen: true})
	vfs.AddFile("/ARCHiVE/backup", VFSFile{Path: "/ARCHiVE/backup", IsDir: true, Seen: true})
	vfs.AddFile("/ARCHiVE/backup/release", VFSFile{Path: "/ARCHiVE/backup/release", IsDir: true, Seen: true})
	vfs.AddFile("/ARCHiVE/visible", VFSFile{Path: "/ARCHiVE/visible", IsDir: true, Seen: true})

	vfs.SetExcludePaths([]string{"/ARCHiVE/backup"})

	if got := vfs.GetFile("/ARCHiVE/backup"); got != nil {
		t.Fatalf("expected excluded path to be absent from VFS, got %+v", got)
	}
	if got := vfs.GetFile("/ARCHiVE/backup/release"); got != nil {
		t.Fatalf("expected excluded subtree path to be absent from VFS, got %+v", got)
	}

	children := vfs.ListDirectory("/ARCHiVE")
	if len(children) != 1 || children[0].Path != "/ARCHiVE/visible" {
		t.Fatalf("expected only visible child after exclude, got %+v", children)
	}

	vfs.AddFile("/ARCHiVE/backup/new-release", VFSFile{Path: "/ARCHiVE/backup/new-release", IsDir: true, Seen: true})
	if got := vfs.GetFile("/ARCHiVE/backup/new-release"); got != nil {
		t.Fatalf("expected new excluded path to be ignored, got %+v", got)
	}
}

// TestRebuildChildrenLockedCanonicalizesPathWithoutMutatingSharedEntry seeds a
// malformed map key directly (bypassing AddFile, which always normalizes the
// key up front) so its stored Path does not match its cleaned form. It then
// grabs a pointer to the pre-rebuild entry the way a concurrent reader would,
// triggers rebuildChildrenLocked via SetProtectedDirs, and asserts: (1) the
// entry is re-keyed under the cleaned path with cp.Path matching that key, and
// (2) the original *VFSFile the "reader" is holding was never mutated in
// place - it must still show the stale, pre-rebuild path. That second check is
// what would fail under the old code, which wrote directly onto the shared
// struct instead of copy-replacing it.
func TestRebuildChildrenLockedCanonicalizesPathWithoutMutatingSharedEntry(t *testing.T) {
	vfs := NewVirtualFileSystem()

	const malformed = "/malformed//x"
	const cleaned = "/malformed/x"
	vfs.files[malformed] = &VFSFile{Path: malformed, IsDir: true, Seen: true}
	readerHeld := vfs.files[malformed]

	vfs.SetProtectedDirs(nil)

	if _, exists := vfs.files[malformed]; exists {
		t.Fatalf("expected malformed key %q to be removed after rebuild", malformed)
	}
	cp, exists := vfs.files[cleaned]
	if !exists || cp == nil {
		t.Fatalf("expected entry to be re-keyed under cleaned path %q", cleaned)
	}
	if cp.Path != cleaned {
		t.Fatalf("expected re-keyed entry's Path to match its key %q, got %q", cleaned, cp.Path)
	}
	if readerHeld.Path != malformed {
		t.Fatalf("expected pre-rebuild entry held by a reader to remain unmutated with Path %q, got %q", malformed, readerHeld.Path)
	}
	if cp == readerHeld {
		t.Fatalf("expected rebuild to copy-replace the entry rather than reuse the same *VFSFile")
	}
}

func TestVFSResolvePathFollowsSymlinkSegments(t *testing.T) {
	vfs := NewVirtualFileSystem()

	vfs.AddFile("/FLAC", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/FLAC/2026-04-27", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/FLAC/2026-04-27/Release-GRP", VFSFile{IsDir: true, Seen: true})
	vfs.AddSymlink("/!Today_FLAC", "/FLAC/2026-04-27")

	got := vfs.ResolvePath("/!Today_FLAC/Release-GRP/file.r01")
	want := "/FLAC/2026-04-27/Release-GRP/file.r01"
	if got != want {
		t.Fatalf("expected resolved path %s, got %s", want, got)
	}
}

func TestVFSAddSymlinkKeepsTargetType(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/X265/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/X265/release/file.r00", VFSFile{Size: 100, Seen: true})

	vfs.AddSymlink("/X265/release-link", "/X265/release")
	if got := vfs.GetFile("/X265/release-link"); got == nil || !got.IsSymlink || !got.IsDir {
		t.Fatalf("expected directory symlink, got %+v", got)
	}

	vfs.AddSymlink("/X265/file-link", "/X265/release/file.r00")
	if got := vfs.GetFile("/X265/file-link"); got == nil || !got.IsSymlink || got.IsDir {
		t.Fatalf("expected file symlink, got %+v", got)
	}
}

func TestVFSSearchDirsDoesNotCountDirectorySymlinkAsFile(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/X265/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/X265/release/file.r00", VFSFile{Size: 100, Seen: true})
	vfs.AddSymlink("/X265/release-link", "/X265/release")

	results := vfs.SearchDirs("X265", 10)
	for _, result := range results {
		if result.Path != "/X265" {
			continue
		}
		if result.Files != 1 || result.Bytes != 100 {
			t.Fatalf("SearchDirs /X265 = files=%d bytes=%d, want files=1 bytes=100", result.Files, result.Bytes)
		}
		return
	}
	t.Fatalf("SearchDirs did not return /X265: %+v", results)
}

func TestVFSAddFilePreservesVerifiedTransferDataAcrossRemerge(t *testing.T) {
	vfs := NewVirtualFileSystem()

	vfs.AddFile("/X265/release/file.r00", VFSFile{
		Size:         476800000,
		LastModified: 1714930000,
		Seen:         true,
		SlaveName:    "LOCAL",
		Checksum:     12345,
		XferTime:     5000,
	})

	vfs.AddFile("/X265/release/file.r00", VFSFile{
		Size:         476800000,
		LastModified: 1714930000,
		Seen:         true,
		SlaveName:    "LOCAL",
	})

	got := vfs.GetFile("/X265/release/file.r00")
	if got == nil {
		t.Fatalf("expected file to remain present")
	}
	if got.Checksum != 12345 {
		t.Fatalf("expected checksum to survive unchanged remerge, got %d", got.Checksum)
	}
	if got.XferTime != 5000 {
		t.Fatalf("expected xfertime to survive unchanged remerge, got %d", got.XferTime)
	}
}

func TestVFSAddFilePreservesStrongOwnerAcrossRescan(t *testing.T) {
	vfs := NewVirtualFileSystem()

	vfs.AddFile("/X265/release/file.r00", VFSFile{
		Size:      476800000,
		Seen:      true,
		SlaveName: "LOCAL",
		Owner:     "Neptun",
		Group:     "iND",
		Checksum:  12345,
		XferTime:  5000,
	})

	vfs.AddFile("/X265/release/file.r00", VFSFile{
		Size:      476800000,
		Seen:      true,
		SlaveName: "LOCAL",
		Owner:     "WeaveFTPd",
		Group:     "root",
	})

	got := vfs.GetFile("/X265/release/file.r00")
	if got == nil {
		t.Fatalf("expected file to remain present")
	}
	if got.Owner != "Neptun" || got.Group != "iND" {
		t.Fatalf("expected strong owner/group to survive rescan, got %s/%s", got.Owner, got.Group)
	}
	if got.Checksum != 12345 || got.XferTime != 5000 {
		t.Fatalf("expected transfer metadata to survive rescan, checksum=%d xfer=%d", got.Checksum, got.XferTime)
	}
}

func TestVFSAddFilePreservesVerifiedTransferDataAcrossRemergeMtimeChange(t *testing.T) {
	vfs := NewVirtualFileSystem()

	vfs.AddFile("/X265/release/file.r00", VFSFile{
		Size:         476800000,
		LastModified: 1714930000,
		Seen:         true,
		SlaveName:    "LOCAL",
		Checksum:     12345,
		XferTime:     5000,
	})

	vfs.AddFile("/X265/release/file.r00", VFSFile{
		Size:         476800000,
		LastModified: 1714931234,
		Seen:         true,
		SlaveName:    "LOCAL",
	})

	got := vfs.GetFile("/X265/release/file.r00")
	if got == nil {
		t.Fatalf("expected file to remain present")
	}
	if got.Checksum != 12345 {
		t.Fatalf("expected checksum to survive same-size remerge, got %d", got.Checksum)
	}
	if got.XferTime != 5000 {
		t.Fatalf("expected xfertime to survive same-size remerge, got %d", got.XferTime)
	}
}

func TestVFSSFVMetadataRequiresCurrentSFVFileWhenStrict(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/X265/release", VFSFile{IsDir: true, Seen: true})
	vfs.SetSFVDataWithChecksum("/X265/release", "release.sfv", 123, map[string]uint32{
		"file.r00": 1,
	})

	if meta := vfs.GetSFVData("/X265/release"); meta != nil {
		t.Fatalf("expected strict sfv metadata without current sfv file to be ignored, got %+v", meta)
	}

	vfs.AddFile("/X265/release/release.sfv", VFSFile{Seen: true, Checksum: 123})
	if meta := vfs.GetSFVData("/X265/release"); meta == nil || len(meta.SFVEntries) != 1 {
		t.Fatalf("expected metadata to become valid when current sfv file exists, got %+v", meta)
	}
}

func TestVFSSFVMetadataRejectsMismatchedSFVChecksum(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/X265/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/X265/release/release.sfv", VFSFile{Seen: true, Checksum: 999})
	vfs.SetSFVDataWithChecksum("/X265/release", "release.sfv", 123, map[string]uint32{
		"file.r00": 1,
	})

	if meta := vfs.GetSFVData("/X265/release"); meta != nil {
		t.Fatalf("expected mismatched sfv checksum metadata to be ignored, got %+v", meta)
	}
}

func TestVFSUpdateFileVerificationRefreshesRaceTruth(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/X265/release", VFSFile{IsDir: true, Seen: true})
	vfs.SetSFVData("/X265/release", "release.sfv", map[string]uint32{
		"file1.r00": 1,
	})
	vfs.AddFile("/X265/release/file1.r00", VFSFile{
		Size:     100,
		Seen:     true,
		Owner:    "n0pe",
		Group:    "Admin",
		XferTime: 0,
		Checksum: 0,
	})

	verifiedBefore := vfs.GetVerifiedSFVPresentFiles("/X265/release")
	if len(verifiedBefore) != 0 {
		t.Fatalf("expected file to be unverified before checksum refresh, got %+v", verifiedBefore)
	}

	usersBefore, _, totalBytesBefore, presentBefore, totalBefore := vfs.GetRaceStats("/X265/release")
	if presentBefore != 0 || totalBefore != 1 || totalBytesBefore != 0 {
		t.Fatalf("expected unknown-CRC file to stay out of race completion, got present=%d total=%d bytes=%d", presentBefore, totalBefore, totalBytesBefore)
	}
	if len(usersBefore) != 0 {
		t.Fatalf("expected unknown-CRC file to stay out of verified race stats, got %+v", usersBefore)
	}

	if !vfs.UpdateFileVerification("/X265/release/file1.r00", 1) {
		t.Fatalf("expected verification update to succeed")
	}

	verified := vfs.GetVerifiedSFVPresentFiles("/X265/release")
	if len(verified) != 1 || !verified["file1.r00"] {
		t.Fatalf("expected verified set to include refreshed file, got %+v", verified)
	}

	_, _, _, presentAfter, totalAfter := vfs.GetRaceStats("/X265/release")
	if presentAfter != 1 || totalAfter != 1 {
		t.Fatalf("expected file to count after checksum refresh, got present=%d total=%d", presentAfter, totalAfter)
	}
}

func TestVFSUpdateFileTransferSizeRepairsStaleZeroListing(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/X265/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/X265/release/file.r15", VFSFile{Seen: true, Size: 0, Checksum: 1})

	if !vfs.UpdateFileTransferSize("/X265/release/file.r15", 400000000) {
		t.Fatalf("expected transfer size update to repair stale zero listing")
	}
	got := vfs.GetFile("/X265/release/file.r15")
	if got == nil {
		t.Fatalf("expected file to remain present")
	}
	if got.Size != 400000000 {
		t.Fatalf("expected repaired size 400000000, got %d", got.Size)
	}
	if vfs.UpdateFileTransferSize("/X265/release/file.r15", 10) {
		t.Fatalf("did not expect transfer size update to shrink existing size")
	}
}

func TestVFSRaceStatsIgnoreVerifiedFilesWithoutXferTime(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/X265/release", VFSFile{IsDir: true, Seen: true})
	vfs.SetSFVData("/X265/release", "release.sfv", map[string]uint32{
		"old.r00":  1,
		"live.r01": 2,
	})
	vfs.AddFile("/X265/release/old.r00", VFSFile{
		Size:     100,
		Seen:     true,
		Checksum: 1,
		XferTime: 0,
		Owner:    "olduser",
		Group:    "Admin",
	})
	vfs.AddFile("/X265/release/live.r01", VFSFile{
		Size:     200,
		Seen:     true,
		Checksum: 2,
		XferTime: 2000,
		Owner:    "liveuser",
		Group:    "Admin",
	})

	users, groups, totalBytes, present, total := vfs.GetRaceStats("/X265/release")
	if present != 2 || total != 2 {
		t.Fatalf("expected both verified files to count toward completeness, got present=%d total=%d", present, total)
	}
	if totalBytes != 300 {
		t.Fatalf("expected total bytes to still reflect verified payload, got %d", totalBytes)
	}
	if len(users) != 1 || users[0].Name != "liveuser" {
		t.Fatalf("expected only xfertime-backed user stats, got %+v", users)
	}
	if len(groups) != 1 || groups[0].Files != 1 || groups[0].Bytes != 200 {
		t.Fatalf("expected group stats to ignore xfertime-less files, got %+v", groups)
	}
}

func TestVFSVerifiedPresentFilesFilteredExcludeUploading(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/X265/release", VFSFile{IsDir: true, Seen: true})
	vfs.SetSFVData("/X265/release", "release.sfv", map[string]uint32{
		"file1.r00": 1,
		"file2.r01": 2,
	})
	vfs.AddFile("/X265/release/file1.r00", VFSFile{Seen: true, Checksum: 1})
	vfs.AddFile("/X265/release/file2.r01", VFSFile{Seen: true, Checksum: 2})

	verified := vfs.GetVerifiedSFVPresentFilesFiltered("/X265/release", map[string]bool{
		"file2.r01": true,
	})
	if len(verified) != 1 || !verified["file1.r00"] || verified["file2.r01"] {
		t.Fatalf("expected uploading file to be excluded from verified set, got %+v", verified)
	}
}

func TestVFSRaceStatsFilteredExcludeUploading(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/X265/release", VFSFile{IsDir: true, Seen: true})
	vfs.SetSFVData("/X265/release", "release.sfv", map[string]uint32{
		"done.r00": 1,
		"live.r01": 2,
	})
	vfs.AddFile("/X265/release/done.r00", VFSFile{
		Size:     100,
		Seen:     true,
		Checksum: 1,
		XferTime: 1000,
		Owner:    "doneuser",
		Group:    "Admin",
	})
	vfs.AddFile("/X265/release/live.r01", VFSFile{
		Size:     200,
		Seen:     true,
		Checksum: 2,
		XferTime: 1000,
		Owner:    "liveuser",
		Group:    "Admin",
	})

	users, groups, totalBytes, present, total := vfs.GetRaceStatsFiltered("/X265/release", map[string]bool{
		"live.r01": true,
	})
	if present != 1 || total != 2 {
		t.Fatalf("expected uploading file to stay out of present count, got present=%d total=%d", present, total)
	}
	if totalBytes != 100 {
		t.Fatalf("expected only completed verified bytes, got %d", totalBytes)
	}
	if len(users) != 1 || users[0].Name != "doneuser" {
		t.Fatalf("expected only completed uploader stats, got %+v", users)
	}
	if len(groups) != 1 || groups[0].Files != 1 || groups[0].Bytes != 100 {
		t.Fatalf("expected only completed group stats, got %+v", groups)
	}
}

func TestVFSRequestMetadataRoundTrip(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/REQUESTS", VFSFile{IsDir: true, Seen: true})
	vfs.SetRequestData("/REQUESTS",
		[]plugin.RequestRecord{{
			Release: "Some.Release-TEST",
			By:      "alice",
			Mode:    "gl",
			For:     "bob",
			Date:    "2026-05-18 18:00",
		}},
		[]plugin.RequestFillRecord{{
			Release:     "Other.Release-TEST",
			RequestedBy: "carol",
			FilledBy:    "dave",
			Date:        "2026-05-18 18:05",
		}},
	)

	requests, fills := vfs.GetRequestData("/REQUESTS")
	if len(requests) != 1 || requests[0].By != "alice" || requests[0].For != "bob" {
		t.Fatalf("unexpected request metadata %+v", requests)
	}
	if len(fills) != 1 || fills[0].FilledBy != "dave" {
		t.Fatalf("unexpected fill metadata %+v", fills)
	}

	requests[0].By = "mutated"
	fills[0].FilledBy = "mutated"

	requests, fills = vfs.GetRequestData("/REQUESTS")
	if requests[0].By != "alice" || fills[0].FilledBy != "dave" {
		t.Fatalf("expected metadata copies, got requests=%+v fills=%+v", requests, fills)
	}
}

func TestVFSRequestMetadataSurvivesDiskRoundTrip(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "vfs.dat")
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/REQUESTS", VFSFile{IsDir: true, Seen: true})
	vfs.SetRequestData("/REQUESTS",
		[]plugin.RequestRecord{{
			Release: "Some.Release-TEST",
			By:      "alice",
			Mode:    "gl",
			Date:    "2026-05-18 18:00",
		}},
		[]plugin.RequestFillRecord{{
			Release:     "Other.Release-TEST",
			RequestedBy: "carol",
			FilledBy:    "dave",
			Date:        "2026-05-18 18:05",
		}},
	)
	if err := vfs.SaveToDisk(filePath); err != nil {
		t.Fatalf("SaveToDisk failed: %v", err)
	}

	loaded := NewVirtualFileSystem()
	if err := loaded.LoadFromDisk(filePath); err != nil {
		t.Fatalf("LoadFromDisk failed: %v", err)
	}
	requests, fills := loaded.GetRequestData("/REQUESTS")
	if len(requests) != 1 || requests[0].Release != "Some.Release-TEST" || requests[0].By != "alice" {
		t.Fatalf("unexpected loaded request metadata %+v", requests)
	}
	if len(fills) != 1 || fills[0].Release != "Other.Release-TEST" || fills[0].FilledBy != "dave" {
		t.Fatalf("unexpected loaded fill metadata %+v", fills)
	}
}

func TestVFSZipExpectedPartsRequiresCurrentDIZFile(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/0DAY/release", VFSFile{IsDir: true, Seen: true})
	vfs.CacheZipExpectedParts("/0DAY/release", 12, 123)

	if expected, ok := vfs.GetZipExpectedParts("/0DAY/release"); ok || expected != 0 {
		t.Fatalf("expected zip metadata without current diz file to be ignored, got expected=%d ok=%v", expected, ok)
	}

	vfs.AddFile("/0DAY/release/release.zip", VFSFile{Seen: true, Size: 100})
	vfs.AddFile("/0DAY/release/file_id.diz", VFSFile{Seen: true, Checksum: 123})
	if expected, ok := vfs.GetZipExpectedParts("/0DAY/release"); !ok || expected != 12 {
		t.Fatalf("expected zip metadata to become valid with current diz file, got expected=%d ok=%v", expected, ok)
	}

	vfs.CacheZipExpectedParts("/0DAY/release", 0, 0)
	if expected, ok := vfs.GetZipExpectedParts("/0DAY/release"); ok || expected != 0 {
		t.Fatalf("expected zip metadata clear to remove cached value, got expected=%d ok=%v", expected, ok)
	}
}

func TestVFSZipExpectedPartsRejectsMismatchedDIZChecksum(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/0DAY/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/0DAY/release/release.zip", VFSFile{Seen: true, Size: 100})
	vfs.AddFile("/0DAY/release/file_id.diz", VFSFile{Seen: true, Checksum: 999})
	vfs.CacheZipExpectedParts("/0DAY/release", 12, 123)

	if expected, ok := vfs.GetZipExpectedParts("/0DAY/release"); ok || expected != 0 {
		t.Fatalf("expected mismatched diz checksum metadata to be ignored, got expected=%d ok=%v", expected, ok)
	}
}

func TestVFSZipExpectedPartsRequireCurrentZipArchive(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/0DAY/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/0DAY/release/file_id.diz", VFSFile{Seen: true, Checksum: 123})
	vfs.CacheZipExpectedParts("/0DAY/release", 12, 123)

	if expected, ok := vfs.GetZipExpectedParts("/0DAY/release"); ok || expected != 0 {
		t.Fatalf("expected zip metadata without a current zip archive to be ignored, got expected=%d ok=%v", expected, ok)
	}
}

func TestVFSDeleteDIZClearsZipMetadata(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/0DAY/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/0DAY/release/release.zip", VFSFile{Seen: true, Size: 100})
	vfs.AddFile("/0DAY/release/file_id.diz", VFSFile{Seen: true, Checksum: 123})
	vfs.CacheZipExpectedParts("/0DAY/release", 12, 123)

	vfs.DeleteFile("/0DAY/release/file_id.diz")

	if expected, ok := vfs.GetZipExpectedParts("/0DAY/release"); ok || expected != 0 {
		t.Fatalf("expected deleting file_id.diz to clear zip metadata, got expected=%d ok=%v", expected, ok)
	}
}

func TestVFSRenameDIZAwayClearsZipMetadata(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/0DAY/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/0DAY/release/release.zip", VFSFile{Seen: true, Size: 100})
	vfs.AddFile("/0DAY/release/file_id.diz", VFSFile{Seen: true, Checksum: 123})
	vfs.CacheZipExpectedParts("/0DAY/release", 12, 123)

	vfs.RenameFile("/0DAY/release/file_id.diz", "/0DAY/release/file_id.txt")

	if expected, ok := vfs.GetZipExpectedParts("/0DAY/release"); ok || expected != 0 {
		t.Fatalf("expected renaming file_id.diz away to clear zip metadata, got expected=%d ok=%v", expected, ok)
	}
}

func TestVFSDeleteLastZipClearsZipMetadata(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/0DAY/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/0DAY/release/release.zip", VFSFile{Seen: true, Size: 100})
	vfs.AddFile("/0DAY/release/file_id.diz", VFSFile{Seen: true, Checksum: 123})
	vfs.CacheZipExpectedParts("/0DAY/release", 12, 123)

	vfs.DeleteFile("/0DAY/release/release.zip")

	if expected, ok := vfs.GetZipExpectedParts("/0DAY/release"); ok || expected != 0 {
		t.Fatalf("expected deleting the last zip archive to clear zip metadata, got expected=%d ok=%v", expected, ok)
	}
}

func TestVFSZipPayloadPreservesStrongerCompletedSizeOnWeakOverwrite(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/0DAY/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/0DAY/release/part1.zip", VFSFile{
		Seen:         true,
		Size:         4096,
		Owner:        "steel",
		Group:        "iND",
		XferTime:     1500,
		Checksum:     0x12345678,
		LastModified: 1,
	})

	vfs.AddFile("/0DAY/release/part1.zip", VFSFile{
		Seen:         true,
		Size:         1024,
		Owner:        "WeaveFTPd",
		Group:        "root",
		LastModified: 2,
	})

	got := vfs.GetFile("/0DAY/release/part1.zip")
	if got == nil {
		t.Fatalf("expected zip payload to remain present")
	}
	if got.Size != 4096 {
		t.Fatalf("expected stronger completed size 4096 to survive weak overwrite, got %d", got.Size)
	}
	if got.Checksum != 0x12345678 || got.XferTime != 1500 {
		t.Fatalf("expected transfer metadata to survive weak overwrite, checksum=%08X xfer=%d", got.Checksum, got.XferTime)
	}
}

func TestVFSNonZipPreservesStrongerCompletedSizeOnWeakOverwrite(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/MP3/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/MP3/release/release.sfv", VFSFile{
		Seen:         true,
		Size:         2048,
		Owner:        "steel",
		Group:        "iND",
		XferTime:     750,
		Checksum:     0x98765432,
		LastModified: 1,
	})

	vfs.AddFile("/MP3/release/release.sfv", VFSFile{
		Seen:         true,
		Size:         0,
		Owner:        "WeaveFTPd",
		Group:        "root",
		LastModified: 2,
	})

	got := vfs.GetFile("/MP3/release/release.sfv")
	if got == nil {
		t.Fatalf("expected sfv to remain present")
	}
	if got.Size != 2048 {
		t.Fatalf("expected completed sfv size 2048 to survive weak overwrite, got %d", got.Size)
	}
	if got.Checksum != 0x98765432 || got.XferTime != 750 {
		t.Fatalf("expected transfer metadata to survive weak overwrite, checksum=%08X xfer=%d", got.Checksum, got.XferTime)
	}
}

func TestVFSHydrateRaceFileRestoresStrongerZipSize(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/0DAY/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/0DAY/release/part1.zip", VFSFile{
		Seen:         true,
		Size:         1024,
		Owner:        "WeaveFTPd",
		Group:        "root",
		LastModified: 1,
	})

	if !vfs.HydrateRaceFile("/0DAY/release/part1.zip", "steel", "iND", 4096, 1500, 0x12345678) {
		t.Fatalf("expected hydrate to update weak zip payload metadata")
	}

	got := vfs.GetFile("/0DAY/release/part1.zip")
	if got == nil {
		t.Fatalf("expected hydrated zip payload to remain present")
	}
	if got.Size != 4096 {
		t.Fatalf("expected hydrate to restore size 4096, got %d", got.Size)
	}
	if got.Owner != "steel" || got.Group != "iND" {
		t.Fatalf("expected hydrate to restore owner/group steel/iND, got %s/%s", got.Owner, got.Group)
	}
	if got.Checksum != 0x12345678 || got.XferTime != 1500 {
		t.Fatalf("expected hydrate to restore transfer metadata, checksum=%08X xfer=%d", got.Checksum, got.XferTime)
	}
}

func TestVFSHydrateRaceFileRestoresZeroByteListingSize(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/X265/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/X265/release/release.sfv", VFSFile{Seen: true, Size: 10, Checksum: 123})
	vfs.SetSFVDataWithChecksum("/X265/release", "release.sfv", 123, map[string]uint32{
		"file.r15": 0x12345678,
	})
	vfs.AddFile("/X265/release/file.r15", VFSFile{
		Seen:         true,
		Size:         0,
		Owner:        "WeaveFTPd",
		Group:        "root",
		XferTime:     1500,
		Checksum:     0x12345678,
		LastModified: 1,
	})

	_, _, _, present, total := vfs.GetRaceStats("/X265/release")
	if present != 1 || total != 1 {
		t.Fatalf("expected checksum metadata to make release complete before hydration, present=%d total=%d", present, total)
	}

	if !vfs.HydrateRaceFile("/X265/release/file.r15", "steel", "iND", 400000000, 1500, 0x12345678) {
		t.Fatalf("expected hydrate to repair stale zero-byte listing size")
	}

	got := vfs.GetFile("/X265/release/file.r15")
	if got == nil {
		t.Fatalf("expected hydrated file to remain present")
	}
	if got.Size != 400000000 {
		t.Fatalf("expected hydrate to restore listing size 400000000, got %d", got.Size)
	}
	if got.Checksum != 0x12345678 {
		t.Fatalf("expected checksum to remain verified, got %08X", got.Checksum)
	}
}

func TestVFSGetReleaseStatusForSFVTracksMissingFiles(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/MP3/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/MP3/release/release.sfv", VFSFile{Seen: true, Size: 10, Checksum: 123})
	vfs.AddFile("/MP3/release/release.nfo", VFSFile{Seen: true, Size: 10})
	vfs.SetSFVDataWithChecksum("/MP3/release", "release.sfv", 123, map[string]uint32{
		"01-track.mp3": 1,
		"02-track.mp3": 2,
	})
	vfs.AddFile("/MP3/release/01-track.mp3", VFSFile{Seen: true, Size: 100, Checksum: 1})

	status, ok := vfs.GetReleaseStatus("/MP3/release")
	if !ok {
		t.Fatalf("expected release status to be available")
	}
	if status.Kind != "sfv" {
		t.Fatalf("expected sfv kind, got %q", status.Kind)
	}
	if status.Present != 1 || status.Total != 2 {
		t.Fatalf("expected sfv present/total 1/2, got %d/%d", status.Present, status.Total)
	}
	if len(status.MissingFiles) != 1 || status.MissingFiles[0] != "02-track.mp3" {
		t.Fatalf("expected one missing file 02-track.mp3, got %#v", status.MissingFiles)
	}
}

func TestVFSGetReleaseStatusForSFVUsesNormalizedPresentFileKeys(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/MP3/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/MP3/release/release.sfv", VFSFile{Seen: true, Size: 10, Checksum: 123})
	vfs.SetSFVDataWithChecksum("/MP3/release", "release.sfv", 123, map[string]uint32{
		"\ufeff01-Track.MP3":  1,
		"./disc/02-track.mp3": 2,
	})
	vfs.AddFile("/MP3/release/01-track.mp3", VFSFile{Seen: true, Size: 100, Checksum: 1})

	status, ok := vfs.GetReleaseStatus("/MP3/release")
	if !ok {
		t.Fatalf("expected release status to be available")
	}
	if status.Present != 1 || status.Total != 2 {
		t.Fatalf("expected sfv present/total 1/2, got %d/%d", status.Present, status.Total)
	}
	if len(status.MissingFiles) != 1 || status.MissingFiles[0] != "02-track.mp3" {
		t.Fatalf("expected one missing file 02-track.mp3, got %#v", status.MissingFiles)
	}
}

func TestVFSGetReleaseStatusForSFVTreatsChecksumMismatchAsMissing(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/MP3/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/MP3/release/release.sfv", VFSFile{Seen: true, Size: 10, Checksum: 123})
	vfs.SetSFVDataWithChecksum("/MP3/release", "release.sfv", 123, map[string]uint32{
		"01-track.mp3": 1,
		"02-track.mp3": 2,
	})
	vfs.AddFile("/MP3/release/01-track.mp3", VFSFile{Seen: true, Size: 100, Checksum: 1})
	vfs.AddFile("/MP3/release/02-track.mp3", VFSFile{Seen: true, Size: 100, Checksum: 999})

	status, ok := vfs.GetReleaseStatus("/MP3/release")
	if !ok {
		t.Fatalf("expected release status to be available")
	}
	if status.Present != 1 || status.Total != 2 {
		t.Fatalf("expected sfv present/total 1/2, got %d/%d", status.Present, status.Total)
	}
	if len(status.MissingFiles) != 1 || status.MissingFiles[0] != "02-track.mp3" {
		t.Fatalf("expected checksum mismatch to be treated as missing, got %#v", status.MissingFiles)
	}
}

func TestVFSGetReleaseStatusForZipUsesCachedExpectedParts(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/0DAY/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/0DAY/release/file_id.diz", VFSFile{Seen: true, Checksum: 321})
	vfs.AddFile("/0DAY/release/a.zip", VFSFile{Seen: true, Size: 100})
	vfs.AddFile("/0DAY/release/b.z01", VFSFile{Seen: true, Size: 100})
	vfs.CacheZipExpectedParts("/0DAY/release", 3, 321)

	status, ok := vfs.GetReleaseStatus("/0DAY/release")
	if !ok {
		t.Fatalf("expected release status to be available")
	}
	if status.Kind != "zip" {
		t.Fatalf("expected zip kind, got %q", status.Kind)
	}
	if status.Present != 2 || status.Total != 3 {
		t.Fatalf("expected zip present/total 2/3, got %d/%d", status.Present, status.Total)
	}
}

func TestVFSGetZipRaceStatsCountsZipPayloads(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/0DAY/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/0DAY/release/file_id.diz", VFSFile{Seen: true, Size: 20})
	vfs.AddFile("/0DAY/release/core.nfo", VFSFile{Seen: true, Size: 30})
	vfs.AddFile("/0DAY/release/a.zip", VFSFile{
		Seen:         true,
		Size:         100,
		Owner:        "racer",
		Group:        "iND",
		LastModified: 100,
		XferTime:     1000,
	})
	vfs.AddFile("/0DAY/release/b.z01", VFSFile{
		Seen:         true,
		Size:         200,
		Owner:        "racer",
		Group:        "iND",
		LastModified: 101,
		XferTime:     2000,
	})
	vfs.CacheZipExpectedParts("/0DAY/release", 3, 0)

	users, groups, bytes, present, total := vfs.GetZipRaceStats("/0DAY/release")
	if present != 2 || total != 3 || bytes != 300 {
		t.Fatalf("expected zip stats 2/3 300 bytes, got present=%d total=%d bytes=%d", present, total, bytes)
	}
	if len(users) != 1 || users[0].Name != "racer" || users[0].Files != 2 || users[0].Bytes != 300 {
		t.Fatalf("unexpected zip user stats: %#v", users)
	}
	if len(groups) != 1 || groups[0].Name != "iND" || groups[0].Files != 2 || groups[0].Bytes != 300 {
		t.Fatalf("unexpected zip group stats: %#v", groups)
	}
}

func TestVFSListDirectoryIgnoresMislinkedDeepChildren(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/MP3", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/MP3/0519", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/MP3/0519/release", VFSFile{IsDir: true, Seen: true})
	vfs.AddFile("/MP3/0519/release/track.mp3", VFSFile{Seen: true, Size: 1234})

	vfs.mu.Lock()
	vfs.ensureChildrenBucketLocked("/")
	vfs.children["/"]["/MP3/0519/release/track.mp3"] = struct{}{}
	vfs.mu.Unlock()

	rootEntries := vfs.ListDirectory("/")
	for _, entry := range rootEntries {
		if entry == nil {
			continue
		}
		if entry.Path == "/MP3/0519/release/track.mp3" {
			t.Fatalf("expected root listing to ignore mislinked deep child")
		}
	}
}

// TestVFSConcurrentReadWriteNoRace guards the copy-on-write invariant: readers
// holding a *VFSFile from GetFile/ListDirectory must never observe a torn
// write, because mutators must replace the map entry rather than editing the
// struct a reader may already hold. Run with -race; it also passes without
// -race but that proves nothing about the underlying data race.
func TestVFSConcurrentReadWriteNoRace(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/race", VFSFile{IsDir: true, Seen: true})
	paths := make([]string, 0, 8)
	for i := 0; i < 8; i++ {
		p := filepath.Join("/race", strings.Repeat("f", i+1)+".rar")
		vfs.AddFile(p, VFSFile{Size: 100, Seen: true, SlaveName: "LOCAL"})
		paths = append(paths, p)
	}

	done := make(chan struct{})
	var readersWG, writersWG sync.WaitGroup

	readers := 8
	readersWG.Add(readers)
	for i := 0; i < readers; i++ {
		go func() {
			defer readersWG.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				if f := vfs.GetFile(paths[0]); f != nil {
					_ = f.Path
					_ = f.Size
					_ = f.Checksum
					_ = f.SlaveName
				}
				for _, f := range vfs.ListDirectory("/race") {
					_ = f.Path
					_ = f.LastModified
				}
				_ = vfs.GetAllFiles()
			}
		}()
	}

	writers := 4
	writersWG.Add(writers)
	for i := 0; i < writers; i++ {
		go func() {
			defer writersWG.Done()
			for iter := 0; iter < 200; iter++ {
				path := paths[iter%len(paths)]
				switch iter % 8 {
				case 0:
					vfs.Chmod(path, 0644)
				case 1:
					vfs.UpdateFileVerification(path, uint32(iter))
				case 2:
					vfs.HydrateRaceFile(path, "owner", "group", int64(iter+1), int64(iter+1), uint32(iter+1))
				case 3:
					vfs.RenameFile(path, path)
				case 4:
					vfs.MarkSubtreeUnseen("LOCAL", "/race")
				case 5:
					// SetProtectedDirs rebuilds the children index (rebuildChildrenLocked);
					// keep "/race" itself in the protected set so it survives the
					// unowned-top-level-dir prune this call also performs.
					vfs.SetProtectedDirs([]string{"/race", "/other-protected"})
				case 6:
					// Scoped away from "/race" because SetHiddenPaths prunes any path
					// under the hidden set, which would delete the entries the reader
					// goroutines are concurrently reading.
					vfs.SetHiddenPaths([]string{"/other-hidden"})
				case 7:
					// Scoped away from "/race" for the same reason as SetHiddenPaths.
					vfs.SetExcludePaths([]string{"/other-excluded"})
				}
			}
		}()
	}

	writersWG.Wait()
	close(done)
	readersWG.Wait()
}

func TestMutateFileLockedReturnsFalseForMissingPath(t *testing.T) {
	vfs := NewVirtualFileSystem()

	vfs.mu.Lock()
	ok := vfs.mutateFileLocked("/nope", func(cp *VFSFile) { cp.Mode = 1 })
	vfs.mu.Unlock()
	if ok {
		t.Fatalf("expected mutateFileLocked to return false for a missing path")
	}
	if got := vfs.GetFile("/nope"); got != nil {
		t.Fatalf("expected GetFile to still be nil for a missing path, got %+v", got)
	}

	vfs.AddFile("/present", VFSFile{Mode: 0644, Seen: true})
	vfs.mu.Lock()
	ok = vfs.mutateFileLocked("/present", func(cp *VFSFile) { cp.Mode = 0755 })
	vfs.mu.Unlock()
	if !ok {
		t.Fatalf("expected mutateFileLocked to return true for an existing path")
	}
	if got := vfs.GetFile("/present"); got == nil || got.Mode != 0755 {
		t.Fatalf("expected mutateFileLocked change to be visible via GetFile, got %+v", got)
	}
}

// TestCleanVFSPathIsRootedAndIdempotent is an adversarial table test guarding
// against cleanVFSPath ever again cleaning a path before rooting it, which
// previously let a relative input containing ".." survive as a malformed,
// out-of-tree map key (e.g. "foo/../../bar" used to become "/../bar").
func TestCleanVFSPathIsRootedAndIdempotent(t *testing.T) {
	cases := []string{
		"foo/../../bar",
		"..",
		"/..",
		"../../",
		"a/./b",
		"a//b/",
		"  /x  ",
		"",
		".",
		"\\windows\\style",
		"/../bar",
		"/a/b/../../../c",
	}

	for _, in := range cases {
		got := cleanVFSPath(in)
		if !strings.HasPrefix(got, "/") {
			t.Errorf("cleanVFSPath(%q) = %q, expected result to start with %q", in, got, "/")
		}
		for _, seg := range strings.Split(got, "/") {
			if seg == ".." {
				t.Errorf("cleanVFSPath(%q) = %q, expected no %q path segment", in, got, "..")
			}
		}
		twice := cleanVFSPath(got)
		if twice != got {
			t.Errorf("cleanVFSPath(%q) = %q, expected idempotence but cleanVFSPath(%q) = %q", in, got, got, twice)
		}
	}
}

// TestFileExistsMatchesGetFilePresence asserts FileExists and GetFile agree on
// presence for every path, including relative/dotdot-ish spellings and paths
// that are hidden or excluded. Entries under /HIDDEN and /EXCLUDED are seeded
// by writing directly to vfs.files (bypassing AddFile, which already refuses
// to insert hidden/excluded paths) so the isHiddenPathLocked/isExcludedPathLocked
// short-circuits inside FileExists/GetFile are the only thing keeping them
// from being reported as present.
func TestFileExistsMatchesGetFilePresence(t *testing.T) {
	vfs := NewVirtualFileSystem()
	vfs.AddFile("/VISIBLE/a.txt", VFSFile{Size: 1, Seen: true})
	vfs.SetHiddenPaths([]string{"/HIDDEN"})
	vfs.SetExcludePaths([]string{"/EXCLUDED"})

	vfs.mu.Lock()
	vfs.files["/HIDDEN/a.txt"] = &VFSFile{Path: "/HIDDEN/a.txt", Size: 1, Seen: true}
	vfs.files["/EXCLUDED/a.txt"] = &VFSFile{Path: "/EXCLUDED/a.txt", Size: 1, Seen: true}
	vfs.mu.Unlock()

	cases := []string{
		"/VISIBLE/a.txt",
		"/HIDDEN/a.txt",
		"/EXCLUDED/a.txt",
		"/does/not/exist",
		"VISIBLE/a.txt",
		"./VISIBLE/a.txt",
		"../VISIBLE/a.txt",
		"VISIBLE/../HIDDEN/a.txt",
		"/VISIBLE//a.txt",
		"  /VISIBLE/a.txt  ",
		"/HIDDEN",
		"/EXCLUDED",
	}

	for _, p := range cases {
		exists := vfs.FileExists(p)
		gotFile := vfs.GetFile(p) != nil
		if exists != gotFile {
			t.Errorf("path %q: FileExists()=%v but (GetFile()!=nil)=%v, expected them to agree", p, exists, gotFile)
		}
	}
}

// TestRebuildChildrenLockedLogsAndCountsCollisions seeds two entries whose
// paths clean to the same canonical key by writing directly to vfs.files
// (matching the style of TestSetProtectedDirsPrunesStaleUnownedRootDirs),
// then triggers a rebuild and asserts exactly one survives (deterministic
// keep-existing: the entry already stored at the canonical key wins) and that
// metrics.VFSRebuildCollisions increased by exactly 1. Since metrics are
// process-wide globals, the test diffs the before/after value rather than
// asserting an absolute count.
func TestRebuildChildrenLockedLogsAndCountsCollisions(t *testing.T) {
	vfs := NewVirtualFileSystem()

	vfs.files["/x"] = &VFSFile{Path: "/x", IsDir: true, Seen: true, SlaveName: "keep"}
	vfs.files["/a/../x"] = &VFSFile{Path: "/a/../x", IsDir: true, Seen: true, SlaveName: "drop"}

	before := metrics.VFSRebuildCollisions.Value()
	vfs.SetProtectedDirs(nil)
	after := metrics.VFSRebuildCollisions.Value()

	if after-before != 1 {
		t.Fatalf("expected VFSRebuildCollisions to increase by exactly 1, before=%d after=%d", before, after)
	}

	if _, exists := vfs.files["/a/../x"]; exists {
		t.Fatalf("expected malformed key %q to be removed after rebuild", "/a/../x")
	}
	survivor, exists := vfs.files["/x"]
	if !exists || survivor == nil {
		t.Fatalf("expected canonical key /x to survive rebuild")
	}
	if survivor.SlaveName != "keep" {
		t.Fatalf("expected the pre-existing entry at the canonical key to survive (deterministic keep-existing), got SlaveName=%q", survivor.SlaveName)
	}
}

// TestVFSSaveToDiskRecordsMetrics confirms SaveToDisk records both a
// duration sample on success and a failure count on error, via the
// process-wide metrics registry. Since those are global counters shared
// across the test binary, this diffs before/after values rather than
// asserting an absolute count (same style as
// TestRebuildChildrenLockedLogsAndCountsCollisions above).
func TestVFSSaveToDiskRecordsMetrics(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "vfs.dat")

	vfs := NewVirtualFileSystem()
	vfs.AddFile("/a.txt", VFSFile{Size: 42, Seen: true})

	beforeCount, _, _ := metrics.VFSSaveDuration.Snapshot()
	if err := vfs.SaveToDisk(filePath); err != nil {
		t.Fatalf("SaveToDisk failed: %v", err)
	}
	afterCount, _, _ := metrics.VFSSaveDuration.Snapshot()
	if afterCount-beforeCount != 1 {
		t.Fatalf("expected VFSSaveDuration sample count to increase by exactly 1, before=%d after=%d", beforeCount, afterCount)
	}

	// Force a failure: make an intermediate path segment a regular file, so
	// os.MkdirAll on the directory portion of the target path errors out.
	blockerFile := filepath.Join(tmpDir, "blocker")
	if err := os.WriteFile(blockerFile, []byte("x"), 0644); err != nil {
		t.Fatalf("failed to create blocker file: %v", err)
	}
	badPath := filepath.Join(blockerFile, "sub", "vfs.dat")

	// Mutate the VFS again so persistVersion != savedVersion and SaveToDisk
	// doesn't short-circuit as a no-op before reaching the failing dir step.
	vfs.AddFile("/b.txt", VFSFile{Size: 7, Seen: true})

	beforeFailures := metrics.VFSSaveFailures.Value()
	if err := vfs.SaveToDisk(badPath); err == nil {
		t.Fatalf("expected SaveToDisk to fail for badPath %q", badPath)
	}
	afterFailures := metrics.VFSSaveFailures.Value()
	if afterFailures-beforeFailures != 1 {
		t.Fatalf("expected VFSSaveFailures to increase by exactly 1, before=%d after=%d", beforeFailures, afterFailures)
	}
}

// TestVFSLoadFromDiskMissingFileStartsFresh confirms pre-existing behavior:
// loading from a path that does not exist returns a nil error and leaves the
// VFS in its fresh (root-only) state.
func TestVFSLoadFromDiskMissingFileStartsFresh(t *testing.T) {
	vfs := NewVirtualFileSystem()
	filePath := filepath.Join(t.TempDir(), "does-not-exist.dat")

	if err := vfs.LoadFromDisk(filePath); err != nil {
		t.Fatalf("LoadFromDisk on missing file returned error: %v", err)
	}
	if len(vfs.files) != 1 {
		t.Fatalf("expected fresh VFS to contain only root, got %d entries: %+v", len(vfs.files), vfs.files)
	}
	if _, ok := vfs.files["/"]; !ok {
		t.Fatalf("expected root entry to be present after loading missing file")
	}
}

// TestVFSLoadFromDiskCorruptFileReturnsErrorAndRenamesEvidence covers the
// double-decode-failure path: when both the modern and legacy gob formats
// fail to decode, LoadFromDisk must return a non-nil error and rename the
// corrupt file aside (filePath + ".corrupt.<unixts>") so the evidence isn't
// silently clobbered by a later SaveToDisk.
func TestVFSLoadFromDiskCorruptFileReturnsErrorAndRenamesEvidence(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "vfs.dat")
	if err := os.WriteFile(filePath, []byte("this is not a valid gob stream, just garbage bytes"), 0644); err != nil {
		t.Fatalf("failed to write garbage file: %v", err)
	}

	vfs := NewVirtualFileSystem()
	if err := vfs.LoadFromDisk(filePath); err == nil {
		t.Fatalf("expected LoadFromDisk to return an error for a corrupt file")
	}

	matches, err := filepath.Glob(filePath + ".corrupt.*")
	if err != nil {
		t.Fatalf("filepath.Glob failed: %v", err)
	}
	if len(matches) != 1 {
		t.Fatalf("expected exactly one renamed corrupt file matching %s.corrupt.*, got %v", filePath, matches)
	}
	if _, err := os.Stat(matches[0]); err != nil {
		t.Fatalf("expected renamed corrupt file to exist at %s: %v", matches[0], err)
	}
	if _, err := os.Stat(filePath); !os.IsNotExist(err) {
		t.Fatalf("expected original corrupt file %s to no longer exist after rename, stat err=%v", filePath, err)
	}
}

// TestVFSLoadFromDiskLegacyBareMapFormatStillLoads proves the legacy fallback
// (a gob-encoded bare map[string]*VFSFile with no wrapper struct) still loads
// successfully with no error and no corrupt-file rename.
func TestVFSLoadFromDiskLegacyBareMapFormatStillLoads(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "vfs.dat")

	legacyFiles := map[string]*VFSFile{
		"/":         {Path: "/", IsDir: true, Seen: true},
		"/RELEASES": {Path: "/RELEASES", IsDir: true, Seen: true, SlaveName: "slave1"},
	}
	f, err := os.Create(filePath)
	if err != nil {
		t.Fatalf("failed to create legacy vfs file: %v", err)
	}
	if err := gob.NewEncoder(f).Encode(legacyFiles); err != nil {
		f.Close()
		t.Fatalf("failed to gob-encode legacy map: %v", err)
	}
	f.Close()

	vfs := NewVirtualFileSystem()
	if err := vfs.LoadFromDisk(filePath); err != nil {
		t.Fatalf("expected legacy bare-map format to load without error, got: %v", err)
	}
	if got := vfs.GetFile("/RELEASES"); got == nil || got.SlaveName != "slave1" {
		t.Fatalf("expected legacy entry /RELEASES to be loaded, got %+v", got)
	}

	matches, err := filepath.Glob(filePath + ".corrupt.*")
	if err != nil {
		t.Fatalf("filepath.Glob failed: %v", err)
	}
	if len(matches) != 0 {
		t.Fatalf("expected no corrupt-file rename for a successfully-loaded legacy file, got %v", matches)
	}
}

// TestVFSLoadFromDiskResetsPersistVersionBeforePruning covers P0.6: a
// snapshot that gets pruned during load (because a path saved as included is
// now configured as excluded) must end up with persistVersion > savedVersion
// so the pruned state is recognized as needing a save, rather than the reset
// of persistVersion/savedVersion to 0 happening AFTER pruning and silently
// discarding the dirty flag pruning set.
func TestVFSLoadFromDiskResetsPersistVersionBeforePruning(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "vfs.dat")

	saved := NewVirtualFileSystem()
	saved.AddFile("/EXCLUDEME", VFSFile{IsDir: true, Seen: true})
	saved.AddFile("/EXCLUDEME/file.txt", VFSFile{Size: 10, Seen: true})
	if err := saved.SaveToDisk(filePath); err != nil {
		t.Fatalf("SaveToDisk failed: %v", err)
	}

	loaded := NewVirtualFileSystem()
	// Set excludePaths directly (bypassing SetExcludePaths, which would prune
	// immediately against the still-fresh VFS) so that LoadFromDisk is the
	// first thing to prune the newly-loaded /EXCLUDEME subtree.
	loaded.excludePaths = map[string]bool{"/EXCLUDEME": true}

	if err := loaded.LoadFromDisk(filePath); err != nil {
		t.Fatalf("LoadFromDisk failed: %v", err)
	}
	if got := loaded.GetFile("/EXCLUDEME"); got != nil {
		t.Fatalf("expected /EXCLUDEME to be pruned on load, still present: %+v", got)
	}
	if loaded.persistVersion <= loaded.savedVersion {
		t.Fatalf("expected persistVersion (%d) > savedVersion (%d) after a load that pruned entries", loaded.persistVersion, loaded.savedVersion)
	}

	// More directly: SaveToDisk should now actually write, since the VFS is
	// dirty relative to its savedVersion (SaveToDisk early-returns nil
	// without writing when persistVersion == savedVersion).
	savePath2 := filepath.Join(dir, "vfs2.dat")
	if err := loaded.SaveToDisk(savePath2); err != nil {
		t.Fatalf("SaveToDisk after load failed: %v", err)
	}
	if _, err := os.Stat(savePath2); err != nil {
		t.Fatalf("expected SaveToDisk to actually write a file after a pruning load, stat err=%v", err)
	}
	if loaded.persistVersion != loaded.savedVersion {
		t.Fatalf("expected savedVersion to catch up to persistVersion after SaveToDisk, persistVersion=%d savedVersion=%d", loaded.persistVersion, loaded.savedVersion)
	}
}

// TestDirtyMarksTrackActualChanges covers P0.5: MarkAllUnseen,
// MarkSubtreeUnseen, resetProtectedDirsLocked and the AddSymlink refresh path
// must only bump persistVersion when they actually rewrite something, not on
// a true no-op pass (which matters because persistVersion also gates
// race-cache publishing elsewhere in the file).
func TestDirtyMarksTrackActualChanges(t *testing.T) {
	t.Run("MarkAllUnseen no-op when slave owns nothing", func(t *testing.T) {
		vfs := NewVirtualFileSystem()
		vfs.AddFile("/RELEASES", VFSFile{IsDir: true, Seen: true, SlaveName: "other"})

		before := vfs.persistVersion
		vfs.MarkAllUnseen("slave-with-nothing")
		if vfs.persistVersion != before {
			t.Fatalf("expected no persistVersion change, before=%d after=%d", before, vfs.persistVersion)
		}
	})

	t.Run("MarkAllUnseen bumps version when it marks an owned path unseen", func(t *testing.T) {
		vfs := NewVirtualFileSystem()
		vfs.AddFile("/RELEASES", VFSFile{IsDir: true, Seen: true, SlaveName: "slave1"})

		before := vfs.persistVersion
		vfs.MarkAllUnseen("slave1")
		if vfs.persistVersion <= before {
			t.Fatalf("expected persistVersion to increase, before=%d after=%d", before, vfs.persistVersion)
		}
		got := vfs.GetFile("/RELEASES")
		if got == nil || got.Seen {
			t.Fatalf("expected /RELEASES to be marked unseen, got %+v", got)
		}
	})

	t.Run("MarkSubtreeUnseen no-op when subtree has no matching slave paths", func(t *testing.T) {
		vfs := NewVirtualFileSystem()
		vfs.AddFile("/RELEASES", VFSFile{IsDir: true, Seen: true, SlaveName: "other"})

		before := vfs.persistVersion
		vfs.MarkSubtreeUnseen("slave-with-nothing", "/RELEASES")
		if vfs.persistVersion != before {
			t.Fatalf("expected no persistVersion change, before=%d after=%d", before, vfs.persistVersion)
		}
	})

	t.Run("MarkSubtreeUnseen bumps version when it marks a matching path unseen", func(t *testing.T) {
		vfs := NewVirtualFileSystem()
		vfs.AddFile("/RELEASES", VFSFile{IsDir: true, Seen: true, SlaveName: "slave1"})
		vfs.AddFile("/RELEASES/file.r00", VFSFile{Size: 1, Seen: true, SlaveName: "slave1"})

		before := vfs.persistVersion
		vfs.MarkSubtreeUnseen("slave1", "/RELEASES")
		if vfs.persistVersion <= before {
			t.Fatalf("expected persistVersion to increase, before=%d after=%d", before, vfs.persistVersion)
		}
	})

	t.Run("resetProtectedDirsLocked no-op when there are no protected dirs", func(t *testing.T) {
		vfs := NewVirtualFileSystem()
		vfs.AddFile("/RELEASES", VFSFile{IsDir: true, Seen: true, SlaveName: "slave1"})

		before := vfs.persistVersion
		vfs.mu.Lock()
		vfs.resetProtectedDirsLocked()
		vfs.mu.Unlock()
		if vfs.persistVersion != before {
			t.Fatalf("expected no persistVersion change, before=%d after=%d", before, vfs.persistVersion)
		}
	})

	t.Run("resetProtectedDirsLocked bumps version when it resets a protected dir", func(t *testing.T) {
		vfs := NewVirtualFileSystem()
		vfs.AddFile("/RELEASES", VFSFile{IsDir: true, Seen: true, SlaveName: "slave1"})
		vfs.SetProtectedDirs([]string{"/RELEASES"})
		// SetProtectedDirs itself may bump persistVersion; snapshot after it
		// settles so this test isolates resetProtectedDirsLocked's own effect.
		vfs.mu.Lock()
		vfs.files["/RELEASES"].Seen = false
		vfs.files["/RELEASES"].SlaveName = "slave1"
		before := vfs.persistVersion
		vfs.resetProtectedDirsLocked()
		vfs.mu.Unlock()
		if vfs.persistVersion <= before {
			t.Fatalf("expected persistVersion to increase, before=%d after=%d", before, vfs.persistVersion)
		}
	})

	t.Run("AddSymlink no-op when refreshing an identical existing link", func(t *testing.T) {
		vfs := NewVirtualFileSystem()
		vfs.AddFile("/X265/release", VFSFile{IsDir: true, Seen: true})
		vfs.AddSymlink("/X265/release-link", "/X265/release")

		before := vfs.persistVersion
		vfs.AddSymlink("/X265/release-link", "/X265/release")
		if vfs.persistVersion != before {
			t.Fatalf("expected no persistVersion change on identical AddSymlink replay, before=%d after=%d", before, vfs.persistVersion)
		}
	})

	t.Run("AddSymlink bumps version when the refreshed link's type actually changes", func(t *testing.T) {
		vfs := NewVirtualFileSystem()
		vfs.AddFile("/X265/release", VFSFile{IsDir: true, Seen: true})
		vfs.AddFile("/X265/file.r00", VFSFile{Size: 1, Seen: true})
		vfs.AddSymlink("/X265/thing-link", "/X265/release")

		// Retarget the underlying VFSFile so a re-add of the same link path
		// with the same LinkTarget observes a different resolved IsDir.
		vfs.mu.Lock()
		vfs.files["/X265/release"].IsDir = false
		before := vfs.persistVersion
		vfs.mu.Unlock()

		vfs.AddSymlink("/X265/thing-link", "/X265/release")
		if vfs.persistVersion <= before {
			t.Fatalf("expected persistVersion to increase when refreshed link type changes, before=%d after=%d", before, vfs.persistVersion)
		}
	})
}

func TestVFSSaveToDiskCreatesBackupOnSecondSave(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "vfs.dat")
	bakPath := filePath + ".bak"

	vfs := NewVirtualFileSystem()
	vfs.AddFile("/RELEASE1", VFSFile{Size: 111, Seen: true})
	if err := vfs.SaveToDisk(filePath); err != nil {
		t.Fatalf("first SaveToDisk failed: %v", err)
	}
	if _, err := os.Stat(bakPath); !os.IsNotExist(err) {
		t.Fatalf("expected no .bak after first save, stat err=%v", err)
	}

	vfs.AddFile("/RELEASE2", VFSFile{Size: 222, Seen: true})
	if err := vfs.SaveToDisk(filePath); err != nil {
		t.Fatalf("second SaveToDisk failed: %v", err)
	}
	if _, err := os.Stat(bakPath); err != nil {
		t.Fatalf("expected .bak to exist after second save: %v", err)
	}

	bakFiles, _, err := decodeVFSSnapshotFile(bakPath)
	if err != nil {
		t.Fatalf("decode .bak failed: %v", err)
	}
	if _, ok := bakFiles["/RELEASE1"]; !ok {
		t.Fatalf("expected .bak to contain first generation's /RELEASE1, got %+v", bakFiles)
	}
	if _, ok := bakFiles["/RELEASE2"]; ok {
		t.Fatalf(".bak should hold the PREVIOUS generation, not the just-written one; found /RELEASE2 in %+v", bakFiles)
	}
}

func TestVFSSaveToDiskSurvivesSimulatedCrashMidSave(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "vfs.dat")

	vfs := NewVirtualFileSystem()
	vfs.AddFile("/GOOD", VFSFile{Size: 42, Seen: true})
	if err := vfs.SaveToDisk(filePath); err != nil {
		t.Fatalf("SaveToDisk failed: %v", err)
	}

	// Simulate an interrupted save: a stray tmp file matching SaveToDisk's
	// naming pattern, left behind with partial/garbage content and never
	// renamed into place.
	strayTmp := filepath.Join(dir, "vfs.dat.crashsim12345.tmp")
	if err := os.WriteFile(strayTmp, []byte("garbage-partial-encode"), 0644); err != nil {
		t.Fatalf("failed to write stray tmp file: %v", err)
	}

	loaded := NewVirtualFileSystem()
	if err := loaded.LoadFromDisk(filePath); err != nil {
		t.Fatalf("LoadFromDisk should succeed despite stray tmp file: %v", err)
	}
	if f := loaded.GetFile("/GOOD"); f == nil || f.Size != 42 {
		t.Fatalf("expected /GOOD to survive load unaffected by stray tmp file, got %+v", f)
	}

	// The stray tmp file itself should still be untouched by LoadFromDisk.
	if _, err := os.Stat(strayTmp); err != nil {
		t.Fatalf("expected stray tmp file to remain on disk: %v", err)
	}
}

func TestVFSSweepOrphanedTempFilesRemovesStaleTmpFiles(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "vfs.dat")

	tmp1 := filepath.Join(dir, "vfs.dat.aaa111.tmp")
	tmp2 := filepath.Join(dir, "vfs.dat.bbb222.tmp")
	tmp3 := filepath.Join(dir, "vfs.dat.ccc333.tmp")
	unrelated := filepath.Join(dir, "vfs.dat.keep-me.txt")

	for _, p := range []string{tmp1, tmp2, tmp3} {
		if err := os.WriteFile(p, []byte("orphan"), 0644); err != nil {
			t.Fatalf("failed to write %s: %v", p, err)
		}
	}
	if err := os.WriteFile(unrelated, []byte("not a tmp file"), 0644); err != nil {
		t.Fatalf("failed to write %s: %v", unrelated, err)
	}

	vfs := NewVirtualFileSystem()
	count := vfs.SweepOrphanedTempFiles(filePath)
	if count != 3 {
		t.Fatalf("expected 3 orphaned tmp files removed, got %d", count)
	}

	for _, p := range []string{tmp1, tmp2, tmp3} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed, stat err=%v", p, err)
		}
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("expected unrelated non-.tmp file to survive the sweep: %v", err)
	}
}

func TestVFSLoadFromDiskRecoversFromBackupWhenPrimaryCorrupt(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "vfs.dat")

	vfs := NewVirtualFileSystem()
	vfs.AddFile("/GEN1", VFSFile{Size: 1, Seen: true})
	if err := vfs.SaveToDisk(filePath); err != nil {
		t.Fatalf("first SaveToDisk (gen1) failed: %v", err)
	}

	vfs.AddFile("/GEN2", VFSFile{Size: 2, Seen: true})
	if err := vfs.SaveToDisk(filePath); err != nil {
		t.Fatalf("second SaveToDisk (gen2) failed: %v", err)
	}

	// Corrupt the primary snapshot (currently gen2); .bak holds gen1 per the
	// backup-rotation-before-rename semantics verified above.
	if err := os.WriteFile(filePath, []byte("not a valid gob stream"), 0644); err != nil {
		t.Fatalf("failed to corrupt primary snapshot: %v", err)
	}

	loaded := NewVirtualFileSystem()
	if err := loaded.LoadFromDisk(filePath); err != nil {
		t.Fatalf("expected LoadFromDisk to recover from backup without error, got: %v", err)
	}
	if f := loaded.GetFile("/GEN1"); f == nil {
		t.Fatalf("expected recovered VFS to contain /GEN1 (gen1, from .bak)")
	}
	if f := loaded.GetFile("/GEN2"); f != nil {
		t.Fatalf("expected recovered VFS NOT to contain /GEN2 (that was only in the corrupted gen2 primary), got %+v", f)
	}

	matches, err := filepath.Glob(filePath + ".corrupt.*")
	if err != nil {
		t.Fatalf("glob for corrupt sibling failed: %v", err)
	}
	if len(matches) != 1 {
		t.Fatalf("expected exactly one vfs.dat.corrupt.* sibling, got %v", matches)
	}
}

func TestVFSSnapshotVersionFieldRoundTrips(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "vfs.dat")

	vfs := NewVirtualFileSystem()
	vfs.AddFile("/SOMETHING", VFSFile{Size: 1, Seen: true})
	if err := vfs.SaveToDisk(filePath); err != nil {
		t.Fatalf("SaveToDisk failed: %v", err)
	}

	f, err := os.Open(filePath)
	if err != nil {
		t.Fatalf("failed to open saved vfs file: %v", err)
	}
	defer f.Close()

	var snapshot vfsSnapshot
	if err := gob.NewDecoder(f).Decode(&snapshot); err != nil {
		t.Fatalf("failed to decode raw snapshot: %v", err)
	}
	if snapshot.Version != vfsSnapshotVersion {
		t.Fatalf("expected snapshot.Version == vfsSnapshotVersion (%d), got %d", vfsSnapshotVersion, snapshot.Version)
	}
}

// TestDeleteFileIfUnchangedRejectsStaleSnapshot simulates a concurrent remerge
// re-adding a path under new slave ownership (a COW rewrite, so it produces a
// new *VFSFile pointer at the same key) between when a caller captured a
// snapshot and when it tries to act on it. DeleteFileIfUnchanged must refuse
// to delete since the entry is no longer the one the caller saw.
func TestDeleteFileIfUnchangedRejectsStaleSnapshot(t *testing.T) {
	vfs := NewVirtualFileSystem()
	path := "/site/GAMES/release/file1.r00"
	vfs.AddFile(path, VFSFile{Size: 1, Seen: true, SlaveName: "slave1"})
	snapshot := vfs.GetFile(path)
	if snapshot == nil {
		t.Fatalf("expected snapshot to be captured")
	}

	// Simulate a remerge re-adding the same path under new ownership.
	vfs.AddFile(path, VFSFile{Size: 1, Seen: true, SlaveName: "slave2"})

	if vfs.DeleteFileIfUnchanged(path, snapshot) {
		t.Fatalf("expected DeleteFileIfUnchanged to reject a stale snapshot")
	}
	if vfs.GetFile(path) == nil {
		t.Fatalf("expected entry to still exist after a rejected delete")
	}
}

// TestDeleteFileIfUnchangedSucceedsWhenSnapshotMatchesCurrent is the happy
// path: no concurrent mutation happened, so the snapshot still matches the
// live entry by pointer identity and the delete should proceed normally.
func TestDeleteFileIfUnchangedSucceedsWhenSnapshotMatchesCurrent(t *testing.T) {
	vfs := NewVirtualFileSystem()
	path := "/site/GAMES/release/file1.r00"
	vfs.AddFile(path, VFSFile{Size: 1, Seen: true, SlaveName: "slave1"})
	snapshot := vfs.GetFile(path)
	if snapshot == nil {
		t.Fatalf("expected snapshot to be captured")
	}

	if !vfs.DeleteFileIfUnchanged(path, snapshot) {
		t.Fatalf("expected DeleteFileIfUnchanged to succeed with a matching snapshot")
	}
	if vfs.GetFile(path) != nil {
		t.Fatalf("expected entry to be gone after a successful delete")
	}
}

// TestRenameFileIfUnchangedRejectsStaleSnapshot mirrors the delete case above
// for rename: a concurrent remerge re-adding from under new ownership must
// cause RenameFileIfUnchanged to refuse the rename and leave the tree intact.
func TestRenameFileIfUnchangedRejectsStaleSnapshot(t *testing.T) {
	vfs := NewVirtualFileSystem()
	from := "/site/GAMES/release/file1.r00"
	to := "/site/GAMES/release/file1.renamed"
	vfs.AddFile(from, VFSFile{Size: 1, Seen: true, SlaveName: "slave1"})
	snapshot := vfs.GetFile(from)
	if snapshot == nil {
		t.Fatalf("expected snapshot to be captured")
	}

	// Simulate a remerge re-adding the same path under new ownership.
	vfs.AddFile(from, VFSFile{Size: 1, Seen: true, SlaveName: "slave2"})

	if vfs.RenameFileIfUnchanged(from, to, snapshot) {
		t.Fatalf("expected RenameFileIfUnchanged to reject a stale snapshot")
	}
	if vfs.GetFile(from) == nil {
		t.Fatalf("expected original path to still exist after a rejected rename")
	}
	if vfs.GetFile(to) != nil {
		t.Fatalf("expected nothing to exist at the rename target after a rejected rename")
	}
}

// TestRenameFileIfUnchangedSucceedsWhenSnapshotMatchesCurrent is the happy
// path for rename: no concurrent mutation happened, so the rename proceeds.
func TestRenameFileIfUnchangedSucceedsWhenSnapshotMatchesCurrent(t *testing.T) {
	vfs := NewVirtualFileSystem()
	from := "/site/GAMES/release/file1.r00"
	to := "/site/GAMES/release/file1.renamed"
	vfs.AddFile(from, VFSFile{Size: 1, Seen: true, SlaveName: "slave1"})
	snapshot := vfs.GetFile(from)
	if snapshot == nil {
		t.Fatalf("expected snapshot to be captured")
	}

	if !vfs.RenameFileIfUnchanged(from, to, snapshot) {
		t.Fatalf("expected RenameFileIfUnchanged to succeed with a matching snapshot")
	}
	if vfs.GetFile(from) != nil {
		t.Fatalf("expected original path to be gone after a successful rename")
	}
	if vfs.GetFile(to) == nil {
		t.Fatalf("expected entry to exist at the rename target after a successful rename")
	}
}

// TestRenameFileIfUnchangedRejectsDirWhenChildMutationBumpsLastModified
// exercises the directory fingerprint branch of vfsEntryUnchangedLocked. A
// "truly unrelated, provably-noop" mutation elsewhere in the tree cannot
// legitimately touch a directory's own fingerprint fields at all (per
// touchAncestorsLocked, a directory's own LastModified is only ever bumped
// when it is itself an ancestor of whatever just changed), so there is no
// clean way to demonstrate a false-positive-tolerant "unrelated change is
// ignored" case without it collapsing into "nothing happened to this dir".
// Instead this test demonstrates the other, equally important half of the
// contract: adding a real child under the snapshotted directory legitimately
// bumps the directory's own LastModified via touchAncestorsLocked walking up
// from the child, and RenameFileIfUnchanged correctly treats that as
// "changed" and refuses the rename - this is the TOCTOU protection working
// as intended, not a false positive.
func TestRenameFileIfUnchangedRejectsDirWhenChildMutationBumpsLastModified(t *testing.T) {
	vfs := NewVirtualFileSystem()
	base := time.Now().Unix() - 1000
	dir := "/site/GAMES/release"
	to := "/site/GAMES/release-renamed"
	vfs.AddFile(dir, VFSFile{IsDir: true, Seen: true, SlaveName: "slave1", LastModified: base})
	snapshot := vfs.GetFile(dir)
	if snapshot == nil {
		t.Fatalf("expected snapshot to be captured")
	}

	// A real child added under dir legitimately bumps dir's own LastModified
	// (touchAncestorsLocked walks up from the child through dir), using an
	// explicit later timestamp so the bump doesn't depend on clock resolution.
	vfs.AddFile(dir+"/newchild.r00", VFSFile{Size: 1, Seen: true, SlaveName: "slave1", LastModified: base + 500})

	current := vfs.GetFile(dir)
	if current == nil || current.LastModified == snapshot.LastModified {
		t.Fatalf("expected dir's LastModified to have been bumped by the child add, got snapshot=%d current=%+v", snapshot.LastModified, current)
	}

	if vfs.RenameFileIfUnchanged(dir, to, snapshot) {
		t.Fatalf("expected RenameFileIfUnchanged to reject a dir whose own LastModified changed")
	}
	if vfs.GetFile(dir) == nil {
		t.Fatalf("expected original dir to still exist after a rejected rename")
	}
	if vfs.GetFile(to) != nil {
		t.Fatalf("expected nothing to exist at the rename target after a rejected rename")
	}
	if vfs.GetFile(dir+"/newchild.r00") == nil {
		t.Fatalf("expected child to still exist under the original dir after a rejected rename")
	}
}
