package models

import (
	"path"
	"strings"
	"testing"
)

func TestEmbyOpenListDeletionUsesIndependentIdentity(t *testing.T) {
	file := embyProviderTestFile(SourceTypeOpenList)
	file.OpenlistMD5 = "md5"
	remote := EmbyRemoteFile{
		FileID:           path.Join(file.Path, file.FileName),
		ParentID:         file.Path,
		FileName:         file.FileName,
		Path:             file.Path,
		OpenlistObjectID: file.OpenlistObjectID,
		OpenlistSHA1:     file.OpenlistSHA1,
		OpenlistMD5:      file.OpenlistMD5,
		FileSize:         file.FileSize,
		MTime:            file.MTime,
	}
	if !strings.HasPrefix(file.PickCode, "https://") || remote.PickCode != "" {
		t.Fatal("fixture must reproduce the stored download URL and empty provider PickCode")
	}
	for _, tc := range []struct {
		name   string
		change func(*EmbyRemoteFile)
		match  bool
	}{
		{name: "download URL is not object identity", match: true},
		{name: "changed object", change: func(f *EmbyRemoteFile) { f.OpenlistObjectID = "replacement" }},
		{name: "changed SHA1", change: func(f *EmbyRemoteFile) { f.OpenlistSHA1 = "replacement" }},
		{name: "changed MD5", change: func(f *EmbyRemoteFile) { f.OpenlistMD5 = "replacement" }},
		{name: "changed size", change: func(f *EmbyRemoteFile) { f.FileSize++ }},
		{name: "changed time", change: func(f *EmbyRemoteFile) { f.MTime++ }},
		{name: "changed parent", change: func(f *EmbyRemoteFile) { f.ParentID = "/elsewhere" }},
		{name: "changed path", change: func(f *EmbyRemoteFile) { f.Path = "/elsewhere" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := remote
			if tc.change != nil {
				tc.change(&current)
			}
			if got := embyRemoteMatches(file, current); got != tc.match {
				t.Errorf("plan identity match=%v, want %v", got, tc.match)
			}
			if got := embyProviderFileMatches(file, current); got != tc.match {
				t.Errorf("provider identity match=%v, want %v", got, tc.match)
			}
		})
	}
	owner := EmbyDeletionOwnerRef{ItemID: "100"}
	target := EmbyDeletionTarget{Kind: "video", File: file, Owners: []EmbyDeletionOwnerRef{owner}}
	owners, ok := embySidecarOwners("Movie,\nPart1.nfo", []EmbyRemoteFile{remote}, []EmbyDeletionTarget{target})
	if !ok || len(owners) != 1 || owners[0] != owner {
		t.Fatalf("download URL prevented exclusive sidecar ownership: owners=%v ok=%v", owners, ok)
	}
}

func TestEmby115DeletionStillChecksPickCode(t *testing.T) {
	file := embyProviderTestFile(SourceType115)
	file.PickCode = "original-code"
	remote := embyRemoteFromFrozen(file)
	remote.PickCode = "replacement-code"
	if embyRemoteMatches(file, remote) || embyProviderFileMatches(file, remote) {
		t.Fatal("changed 115 PickCode was accepted")
	}
}
