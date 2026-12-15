//go:build windows

package winsys

import (
	"strings"
	"testing"
)

func TestParseAndApplyEverythingINIFolders(t *testing.T) {
	initial := strings.Join([]string{
		"; Please make sure Everything is not running before modifying this file.",
		"[Everything]",
		"auto_include_fixed_volumes=1",
		"auto_include_fixed_refs_volumes=1",
		"folders=",
		"folder_monitor_changes=",
		"folder_buffer_size_list=",
		"folder_rescan_if_full_list=",
		"folder_update_types=",
		"folder_update_days=",
		"folder_update_ats=",
		"folder_update_intervals=",
		"folder_update_interval_types=",
		"exclude_folders=",
		"",
	}, "\r\n")

	// Add a drive root, a subfolder with Chinese name, and a UNC share.
	step1 := applyEverythingFolderChanges(
		initial,
		[]string{`H:\`, `H:\工作文档`, `\\192.168.1.10\share`},
		nil,
		true,
		6,
	)

	cfg1 := parseEverythingINIConfig(step1)
	if !cfg1.AutoIncludeFixedNTFS || !cfg1.AutoIncludeFixedReFS {
		t.Fatalf("expected auto include NTFS/ReFS flags preserved: %+v", cfg1)
	}
	if len(cfg1.Folders) != 3 {
		t.Fatalf("expected 3 folders, got %d (%+v)", len(cfg1.Folders), cfg1.Folders)
	}
	if cfg1.Folders[0].Path != `H:` {
		t.Fatalf("expected drive root serialized as H:, got %q", cfg1.Folders[0].Path)
	}
	if cfg1.Folders[1].Path != `H:\工作文档` {
		t.Fatalf("expected Chinese subfolder round-tripped, got %q", cfg1.Folders[1].Path)
	}
	if cfg1.Folders[2].Path != `\\192.168.1.10\share` {
		t.Fatalf("expected UNC share round-tripped, got %q", cfg1.Folders[2].Path)
	}
	for i, row := range cfg1.Folders {
		if row.MonitorChanges != 1 || row.BufferSize != 65536 || row.RescanIfFull != 0 || row.UpdateType != 1 || row.UpdateInterval != 6 || row.UpdateIntervalType != 1 {
			t.Fatalf("row %d unexpected defaults: %+v", i, row)
		}
	}
	if !strings.Contains(step1, "\r\n") {
		t.Fatalf("expected CRLF line endings preserved")
	}
	if !strings.Contains(step1, `folders="H:","H:\\工作文档","\\\\192.168.1.10\\share"`) {
		t.Fatalf("unexpected folders= serialization in:\n%s", step1)
	}

	// Re-adding H:\ with a different interval updates in place without duplicating;
	// removing H:\工作文档 removes only that row while keeping the other 2 intact.
	step2 := applyEverythingFolderChanges(
		step1,
		[]string{`h:\`},
		map[string]bool{canonicalFolderKey(`H:\工作文档`): true},
		false,
		12,
	)
	cfg2 := parseEverythingINIConfig(step2)
	if len(cfg2.Folders) != 2 {
		t.Fatalf("expected 2 folders after update+remove, got %d (%+v)", len(cfg2.Folders), cfg2.Folders)
	}
	if cfg2.Folders[0].Path != `H:` || cfg2.Folders[0].MonitorChanges != 0 || cfg2.Folders[0].UpdateInterval != 12 {
		t.Fatalf("expected H: updated in place, got %+v", cfg2.Folders[0])
	}
	if cfg2.Folders[1].Path != `\\192.168.1.10\share` || cfg2.Folders[1].MonitorChanges != 1 || cfg2.Folders[1].UpdateInterval != 6 {
		t.Fatalf("expected untouched UNC folder preserved, got %+v", cfg2.Folders[1])
	}

	// Removing all folders leaves clean empty keys.
	step3 := applyEverythingFolderChanges(
		step2,
		nil,
		map[string]bool{
			canonicalFolderKey(`H:`):                   true,
			canonicalFolderKey(`\\192.168.1.10\share`): true,
		},
		true,
		6,
	)
	cfg3 := parseEverythingINIConfig(step3)
	if len(cfg3.Folders) != 0 {
		t.Fatalf("expected 0 folders after removing all, got %+v", cfg3.Folders)
	}
	if !strings.Contains(step3, "folders=\r\n") || !strings.Contains(step3, "folder_update_intervals=\r\n") {
		t.Fatalf("expected empty folder keys after removal:\n%s", step3)
	}
}

func TestParseEverythingINIStringListCompatibility(t *testing.T) {
	cases := []struct {
		raw  string
		want []string
	}{
		{raw: ``, want: nil},
		{raw: `"H:","D:\\My,Folder","\\\\nas\\public"`, want: []string{`H:`, `D:\My,Folder`, `\\nas\public`}},
		{raw: `C:\A,D:\B,\\nas\work`, want: []string{`C:\A`, `D:\B`, `\\nas\work`}},
	}
	for _, tc := range cases {
		got := parseEverythingINIStringList(tc.raw)
		if len(got) != len(tc.want) {
			t.Fatalf("parseEverythingINIStringList(%q) = %v, want %v", tc.raw, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("parseEverythingINIStringList(%q)[%d] = %q, want %q", tc.raw, i, got[i], tc.want[i])
			}
		}
	}
}

func TestNormalizeEverythingFolderInput(t *testing.T) {
	got, err := normalizeEverythingFolderInput("h:")
	if err != nil || got != `H:\` {
		t.Fatalf("normalizeEverythingFolderInput(h:) = %q, %v", got, err)
	}
	got, err = normalizeEverythingFolderInput(`\\nas\share\docs\`)
	if err != nil || got != `\\nas\share\docs` {
		t.Fatalf("normalizeEverythingFolderInput(UNC) = %q, %v", got, err)
	}
	if _, err := normalizeEverythingFolderInput("relative/path"); err == nil {
		t.Fatalf("expected relative path rejected")
	}
}

func TestIsLocalPhysicalFileSystemAndDefaultMonitor(t *testing.T) {
	if !isLocalPhysicalFileSystem("exFAT") || !isLocalPhysicalFileSystem("FAT32") || !isLocalPhysicalFileSystem("NTFS") {
		t.Fatalf("expected local physical filesystems to return true")
	}
	for _, remoteFS := range []string{"FUSE-rclone", "WebDAV", "Dokan", "WinFsp", ""} {
		if isLocalPhysicalFileSystem(remoteFS) {
			t.Fatalf("expected virtual/remote fs %q to default monitor_changes=0", remoteFS)
		}
	}
	if defaultMonitorChangesForPath(`\\192.168.1.10\share`) {
		t.Fatalf("expected UNC share to default monitor_changes=0")
	}
}

func TestInspectEverythingIndexOverviewLive(t *testing.T) {
	ov := InspectEverythingIndexOverview("")
	if !ov.Supported {
		t.Fatalf("expected Supported=true on Windows")
	}
	if len(ov.Volumes) == 0 {
		t.Fatalf("expected at least one logical drive detected")
	}
	t.Logf("ConfigPath=%q Running=%v Volumes=%d Folders=%d", ov.ConfigPath, ov.EverythingRunning, len(ov.Volumes), len(ov.Folders))
	for _, v := range ov.Volumes {
		t.Logf("  vol %s (%s) fs=%q type=%s remote=%q access=%v auto=%v folderIdx=%v subs=%v",
			v.Drive, v.Label, v.FileSystem, v.DriveType, v.RemotePath, v.Accessible, v.AutoIndexed, v.FolderIndexed, v.IndexedSubfolders)
	}
	unindexed := ListUnindexedDriveLabels("")
	t.Logf("UnindexedDriveLabels=%v", unindexed)
}
