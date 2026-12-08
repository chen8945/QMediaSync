package models

import (
	"errors"
	"testing"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
)

func embyProviderTestFile(source SourceType) EmbyFrozenFile {
	file := EmbyFrozenFile{SourceType: source, AccountID: 1, AccountIdentity: "owner", FileID: "10", ParentID: "7", Path: "/media", FileName: "Movie,\nPart1.mkv", FileSize: 100, MTime: 1700000000, SHA1: "hash"}
	if source == SourceTypeOpenList {
		file.FileID, file.ParentID = file.Path+"/"+file.FileName, file.Path
		file.SHA1, file.OpenlistObjectID, file.OpenlistSHA1 = "", "object-A", "hash"
		file.PickCode = sanitizeEmbyEvidencePath(helpers.MakeOpenListUrl("https://openlist.example", "test-sign", file.FileID))
	}
	return file
}

func TestEmbyDeleteProviderConstructorOriginalAccount(t *testing.T) {
	setupEmbySnapshotModelTest(t)
	var account Account
	if err := db.Db.First(&account).Error; err != nil {
		t.Fatal(err)
	}
	file := embyProviderTestFile(SourceType115)
	file.AccountID, file.AccountIdentity = account.ID, EmbyAccountIdentity(account)
	if _, err := NewEmbyDeleteProvider(file); err != nil {
		t.Fatal(err)
	}
	file.AccountID = 999
	if _, err := NewEmbyDeleteProvider(file); err == nil {
		t.Fatal("missing original account fell back")
	}
	file.AccountID = account.ID
	file.AccountIdentity = "different-owner"
	if _, err := NewEmbyDeleteProvider(file); !errors.Is(err, ErrEmbyDeleteUnverified) {
		t.Fatal(err)
	}
	file.SourceType = SourceType("unsupported")
	if _, err := NewEmbyDeleteProvider(file); !errors.Is(err, ErrEmbyDeleteUnsupported) {
		t.Fatal(err)
	}
}

func TestEmbyDeleteProviderPhysicalBaiduIdentity(t *testing.T) {
	for _, tc := range []struct{ name, fileID, pickCode, want string }{
		{"real ledger", "/media/Movie.mkv", "10", "10"},
		{"legacy numeric", "10", "", "10"},
		{"contradictory numeric", "10", "11", ""},
		{"wrong path", "/elsewhere/Movie.mkv", "10", ""},
		{"missing fsid", "/media/Movie.mkv", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := EmbyFrozenFile{SourceType: SourceTypeBaiduPan, FileID: tc.fileID, PickCode: tc.pickCode, Path: "/media", FileName: "Movie.mkv"}
			if got := embyFrozenPhysicalID(file); got != tc.want {
				t.Fatalf("ID=%q want=%q", got, tc.want)
			}
		})
	}
}
