package emby

import (
	"testing"

	"qmediasync/internal/models"
)

func TestEmbyDeleteProviderPhysicalBaiduIdentity(t *testing.T) {
	for _, tc := range []struct{ name, fileID, pickCode, want string }{
		{"real ledger", "/media/Movie.mkv", "10", "10"},
		{"legacy numeric", "10", "", "10"},
		{"contradictory numeric", "10", "11", ""},
		{"wrong path", "/elsewhere/Movie.mkv", "10", ""},
		{"missing fsid", "/media/Movie.mkv", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := models.EmbyFrozenFile{SourceType: models.SourceTypeBaiduPan, FileID: tc.fileID, PickCode: tc.pickCode, Path: "/media", FileName: "Movie.mkv"}
			if got := embyFrozenPhysicalID(file); got != tc.want {
				t.Fatalf("ID=%q want=%q", got, tc.want)
			}
		})
	}
}
