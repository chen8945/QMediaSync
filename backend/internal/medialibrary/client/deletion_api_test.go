package embyclientrestgo

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGetDeletionVerificationItemsRequiresCompleteInventory(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"empty", `{"Items":[],"TotalRecordCount":0}`, true},
		{"missing envelope", `{}`, false},
		{"trailing JSON", `{"Items":[],"TotalRecordCount":0}{}`, false},
		{"null items", `{"Items":null,"TotalRecordCount":0}`, false},
		{"missing count", `{"Items":[]}`, false},
		{"negative count", `{"Items":[],"TotalRecordCount":-1}`, false},
		{"early empty", `{"Items":[],"TotalRecordCount":1}`, false},
		{"missing type", `{"Items":[{"Id":"1"}],"TotalRecordCount":1}`, false},
		{"duplicate", `{"Items":[{"Id":"1","Type":"Movie"},{"Id":"1","Type":"Movie"}],"TotalRecordCount":2}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := newEmbyAPITestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/emby/Items" || r.URL.Query().Get("ParentId") != "" || r.URL.Query().Get("UserId") != "" {
					t.Error("verification inventory was scoped")
				}
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			_, err := NewClient(server.URL, "fixture").GetDeletionVerificationItems(t.Context(), "")
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v err=%v", tc.valid, err)
			}
		})
	}
}

func TestGetDeletionVerificationItemsIncludesParentsAndChecksChangingPages(t *testing.T) {
	t.Parallel()
	server := newEmbyAPITestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("Ids") == "123" {
			if q.Get("IncludeItemTypes") != "Movie,Video,Episode,Season,Series" {
				t.Error("parent type was filtered")
			}
			fmt.Fprint(w, `{"Items":[{"Id":"123","Type":"Season"}],"TotalRecordCount":1}`)
			return
		}
		if q.Get("StartIndex") == "0" {
			fmt.Fprint(w, `{"Items":[{"Id":"1","Type":"Movie"}],"TotalRecordCount":2}`)
			return
		}
		fmt.Fprint(w, `{"Items":[{"Id":"2","Type":"Movie"}],"TotalRecordCount":3}`)
	}))
	defer server.Close()
	client := NewClient(server.URL, "fixture")
	items, err := client.GetDeletionVerificationItems(t.Context(), "123")
	if err != nil || len(items) != 1 {
		t.Fatalf("parent missing: %v %v", items, err)
	}
	if _, err := client.GetDeletionVerificationItems(t.Context(), ""); err == nil {
		t.Fatal("changing inventory accepted")
	}
}

func TestHasChildItemsForDeletion(t *testing.T) {
	for _, tc := range []struct {
		name     string
		jellyfin bool
		parentID string
		status   int
		body     string
		want     bool
		wantErr  bool
	}{
		{name: "emby_has_children", parentID: "300", status: http.StatusOK, body: `{"Items":[{"Id":"101","Type":"Episode"}],"TotalRecordCount":1}`, want: true},
		{name: "emby_empty", parentID: "300", status: http.StatusOK, body: `{"Items":[],"TotalRecordCount":0}`, want: false},
		{name: "http_404_fail_closed", parentID: "300", status: http.StatusNotFound, body: `not found`, wantErr: true},
		{name: "missing_total_fail_closed", parentID: "300", status: http.StatusOK, body: `{"Items":[]}`, wantErr: true},
		{name: "jellyfin_uuid_no_media_sources", jellyfin: true, parentID: "11111111-2222-3333-4444-555555555555", status: http.StatusOK, body: `{"Items":[],"TotalRecordCount":0}`, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.jellyfin && r.URL.Path == "/System/Ping" {
					fmt.Fprint(w, `"Jellyfin Server"`)
					return
				}
				if r.URL.Query().Get("Limit") != "1" {
					t.Errorf("Limit=%s want 1", r.URL.Query().Get("Limit"))
				}
				if tc.jellyfin {
					if r.URL.Path != "/Items" || r.URL.Query().Get("ParentId") != "11111111222233334444555555555555" {
						t.Errorf("unexpected jellyfin query: %s?%s", r.URL.Path, r.URL.RawQuery)
					}
					if r.URL.Query().Get("Fields") != "Path" {
						t.Errorf("jellyfin Fields=%q want minimal Path", r.URL.Query().Get("Fields"))
					}
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})
			var server *httptest.Server
			if tc.jellyfin {
				server = httptest.NewServer(handler)
			} else {
				server = newEmbyAPITestServer(handler)
			}
			defer server.Close()
			var c *Client
			if tc.jellyfin {
				c = NewClientForProduct(server.URL, "fixture", ProductJellyfin)
			} else {
				c = NewClient(server.URL, "fixture")
			}
			got, err := c.HasChildItemsForDeletion(t.Context(), tc.parentID)
			if (err != nil) != tc.wantErr || (!tc.wantErr && got != tc.want) {
				t.Fatalf("got=%v err=%v want=(%v, err=%v)", got, err, tc.want, tc.wantErr)
			}
		})
	}
}
