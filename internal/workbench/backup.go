package workbench

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"envdock/internal/middleware"
	"envdock/internal/store"
)

func backupDecode[T any](r store.Record) (T, error) {
	var v T
	d := json.NewDecoder(bytes.NewReader(r.Data))
	d.DisallowUnknownFields()
	e := d.Decode(&v)
	return v, e
}

func validateBackupRecord(r store.Record) error {
	bad := errors.New("备份含有不受支持或无效的工作台记录")
	if r.Kind != "config" && r.Secret != "" {
		return bad
	}
	if r.Kind != "settings" && !isGeneratedID(r.ID) {
		return bad
	}
	switch r.Kind {
	case "config":
		v, e := backupDecode[Config](r)
		if e != nil || v.ID != r.ID || v.Password != nil || v.HasSecret != (r.Secret != "") || !validateText(v.Name, 200, true) || !validateText(v.Type, 50, true) || !validateText(v.Environment, 100, true) || !validateText(v.Address, 2048, true) || !validateText(v.Username, 512, false) || !validateText(v.Note, 8192, false) || !validateText(r.Secret, 16384, false) {
			return bad
		}
		if v.Type == "web" && validURL(v.Address) != nil {
			return bad
		}
	case "favorite":
		v, e := backupDecode[Favorite](r)
		if e != nil || v.ID != r.ID || !validateText(v.Name, 200, true) || !validateText(v.URL, 2048, true) || validURL(v.URL) != nil || !validateText(v.Description, 8192, false) || !validateText(v.Group, 100, false) || len(v.Tags) > 30 {
			return bad
		}
		for _, tag := range v.Tags {
			if !validateText(tag, 100, true) {
				return bad
			}
		}
	case "scene":
		v, e := backupDecode[Scene](r)
		if e != nil || v.ID != r.ID || !validateText(v.Name, 200, true) || validIDs(v.IDs) != nil {
			return bad
		}
		for _, id := range v.IDs {
			if !isGeneratedID(id) {
				return bad
			}
		}
	case "middleware":
		v, e := backupDecode[middleware.Instance](r)
		if e != nil || v.ID != r.ID || !validateText(v.Name, 200, true) || !validateText(v.Kind, 100, true) || !validateText(v.Version, 100, false) {
			return bad
		}
		switch v.Mode {
		case "service":
			if !validateText(v.Service, 256, true) {
				return bad
			}
		case "process", "executable":
			ext := strings.ToLower(filepath.Ext(v.Executable))
			if (ext != ".exe" && ext != ".cmd" && ext != ".bat") || !validateText(v.Executable, 32767, true) {
				return bad
			}
		default:
			return bad
		}
	case "settings":
		v, e := backupDecode[Settings](r)
		if e != nil || r.ID != "desktop" || validateSettings(v) != nil {
			return bad
		}
	default:
		return bad
	}
	return nil
}
