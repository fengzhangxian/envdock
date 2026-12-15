//go:build darwin

package winsys

import (
	"context"
	"errors"
)

// IndexedVolume describes a mounted local or network volume and whether
// the file search engine indexes it automatically.
type IndexedVolume struct {
	Drive             string   `json:"drive"`
	Root              string   `json:"root"`
	Label             string   `json:"label"`
	FileSystem        string   `json:"fileSystem"`
	DriveType         string   `json:"driveType"`
	RemotePath        string   `json:"remotePath,omitempty"`
	Accessible        bool     `json:"accessible"`
	AutoIndexed       bool     `json:"autoIndexed"`
	FolderIndexed     bool     `json:"folderIndexed"`
	IndexedSubfolders []string `json:"indexedSubfolders,omitempty"`
}

// EverythingFolderEntry describes one folder index entry configured in Everything.
type EverythingFolderEntry struct {
	Path                string `json:"path"`
	MonitorChanges      bool   `json:"monitorChanges"`
	UpdateIntervalHours int    `json:"updateIntervalHours"`
	Available           bool   `json:"available"`
}

// EverythingIndexOverview summarizes detected non-NTFS/network volumes and
// Everything's configured folder indexes.
type EverythingIndexOverview struct {
	Supported         bool                    `json:"supported"`
	EverythingRunning bool                    `json:"everythingRunning"`
	ConfigPath        string                  `json:"configPath,omitempty"`
	Volumes           []IndexedVolume         `json:"volumes"`
	Folders           []EverythingFolderEntry `json:"folders"`
}

// EverythingFolderSyncRequest adds or removes folder index entries in Everything.
type EverythingFolderSyncRequest struct {
	Instance            string   `json:"instance"`
	AddPaths            []string `json:"addPaths,omitempty"`
	RemovePaths         []string `json:"removePaths,omitempty"`
	UpdateIntervalHours int      `json:"updateIntervalHours,omitempty"`
	MonitorChanges      *bool    `json:"monitorChanges,omitempty"`
}

// InspectEverythingIndexOverview is not applicable on macOS where Spotlight manages volumes.
func InspectEverythingIndexOverview(_ string) EverythingIndexOverview {
	return EverythingIndexOverview{
		Supported: false,
		Volumes:   []IndexedVolume{},
		Folders:   []EverythingFolderEntry{},
	}
}

// SyncEverythingFolders is only supported on Windows with Everything.
func SyncEverythingFolders(_ context.Context, _ EverythingFolderSyncRequest) (EverythingIndexOverview, EverythingStatus, error) {
	return InspectEverythingIndexOverview(""), DetectEverything(""), errors.New("当前系统由 Spotlight 自动管理索引，无需配置 Everything 文件夹索引")
}

// ListUnindexedDriveLabels returns nil on macOS.
func ListUnindexedDriveLabels(_ string) []string {
	return nil
}

// InvalidateEverythingVolumeCache is a no-op on macOS.
func InvalidateEverythingVolumeCache() {}
