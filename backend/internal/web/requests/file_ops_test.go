package requests

import (
	"errors"
	"testing"

	"qmediasync/internal/validation"
)

func TestRemoteFileOpsRejectRootAndInvalidFileIDs(t *testing.T) {
	invalidIDs := []struct {
		name   string
		fileID string
	}{
		{name: "empty", fileID: ""},
		{name: "spaces_only", fileID: "   "},
		{name: "root_115_zero", fileID: "0"},
		{name: "untrimmed_root_115_zero", fileID: " 0 "},
		{name: "tab_root_115_zero", fileID: "\t0\n"},
		{name: "double_zero", fileID: "00"},
		{name: "triple_zero", fileID: "000"},
		{name: "plus_zero", fileID: "+0"},
		{name: "minus_zero", fileID: "-0"},
		{name: "plus_double_zero", fileID: "+00"},
		{name: "minus_double_zero", fileID: "-00"},
		{name: "padded_double_zero", fileID: " 00 "},
		{name: "tab_minus_zero", fileID: "\t-0\n"},
		{name: "root_slash", fileID: "/"},
		{name: "double_slash", fileID: "//"},
		{name: "triple_slash", fileID: "///"},
		{name: "dot", fileID: "."},
		{name: "dotdot", fileID: ".."},
		{name: "slash_dot", fileID: "/."},
		{name: "slash_dotdot", fileID: "/.."},
		{name: "traversal_to_root", fileID: "/a/.."},
		{name: "nested_traversal_to_root", fileID: "/a/b/../.."},
		{name: "nested_dotdot_segment", fileID: "/movies/sub/.."},
		{name: "nested_dot_segment", fileID: "/movies/."},
		{name: "mid_dot_segment", fileID: "/movies/./a.mkv"},
		{name: "mid_dotdot_segment", fileID: "/movies/../secret.mkv"},
		{name: "relative_traversal_to_root", fileID: "a/.."},
		{name: "backslash_root", fileID: `\`},
		{name: "double_backslash_root", fileID: `\\`},
		{name: "backslash_dotdot", fileID: `\..`},
		{name: "backslash_traversal_to_root", fileID: `\a\..`},
		{name: "backslash_nested_dotdot", fileID: `\movies\sub\..`},
		{name: "backslash_nested_dot", fileID: `\movies\.`},
	}

	for _, tc := range invalidIDs {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if err := (DeleteDirRequest{AccountID: 1, FileID: tc.fileID}).Validate(); err == nil {
				t.Fatalf("DeleteDirRequest.Validate(%q) = nil, want error", tc.fileID)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "file_id" {
				t.Fatalf("DeleteDirRequest.Validate(%q) err = %v, want file_id validation error", tc.fileID, err)
			}

			if err := (RenameFileRequest{AccountID: 1, FileID: tc.fileID, NewName: "renamed.mkv"}).Validate(); err == nil {
				t.Fatalf("RenameFileRequest.Validate(%q) = nil, want error", tc.fileID)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "file_id" {
				t.Fatalf("RenameFileRequest.Validate(%q) err = %v, want file_id validation error", tc.fileID, err)
			}

			if err := (DeleteFilesRequest{AccountID: 1, FileIDs: []string{"/valid", tc.fileID}}).Validate(); err == nil {
				t.Fatalf("DeleteFilesRequest.Validate(%q) = nil, want error", tc.fileID)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "file_ids" {
				t.Fatalf("DeleteFilesRequest.Validate(%q) err = %v, want file_ids validation error", tc.fileID, err)
			}

			if err := (MoveFilesRequest{AccountID: 1, FileIDs: []string{tc.fileID}, TargetParentID: "/dest"}).Validate(); err == nil {
				t.Fatalf("MoveFilesRequest.Validate(%q) = nil, want error", tc.fileID)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "file_ids" {
				t.Fatalf("MoveFilesRequest.Validate(%q) err = %v, want file_ids validation error", tc.fileID, err)
			}

			if err := (CopyFilesRequest{AccountID: 1, FileIDs: []string{tc.fileID}, TargetParentID: "0"}).Validate(); err == nil {
				t.Fatalf("CopyFilesRequest.Validate(%q) = nil, want error", tc.fileID)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "file_ids" {
				t.Fatalf("CopyFilesRequest.Validate(%q) err = %v, want file_ids validation error", tc.fileID, err)
			}
		})
	}
}

func TestRemoteFileOpsAllowValidEntriesAndRootDestinations(t *testing.T) {
	validIDs := []struct {
		name   string
		fileID string
	}{
		{name: "literal_space_in_root", fileID: "/ "},
		{name: "trailing_space_entry", fileID: "/Movies/a.mkv "},
		{name: "numeric_115_id", fileID: "12345"},
		{name: "padded_numeric_115_id", fileID: " 12345 "},
		{name: "root_child_named_zero", fileID: "/0"},
		{name: "root_child_named_double_zero", fileID: "/00"},
		{name: "nested_path", fileID: "/Movies/2026/film.mkv"},
		{name: "comma_in_remote_filename", fileID: "/Movies/Good, Bad.mkv"},
		{name: "double_dots_inside_filename", fileID: "/movies/foo..bar.mkv"},
		{name: "single_dot_inside_filename", fileID: "/movies/a.b.mkv"},
		{name: "hidden_file_with_leading_dot", fileID: "/movies/.hidden"},
		{name: "hidden_file_with_double_leading_dot", fileID: "/movies/..hidden"},
	}

	for _, tc := range validIDs {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			if err := (DeleteDirRequest{AccountID: 1, FileID: tc.fileID}).Validate(); err != nil {
				t.Fatalf("DeleteDirRequest.Validate(%q) error = %v", tc.fileID, err)
			}
			if err := (RenameFileRequest{AccountID: 1, FileID: tc.fileID, NewName: "renamed.mkv"}).Validate(); err != nil {
				t.Fatalf("RenameFileRequest.Validate(%q) error = %v", tc.fileID, err)
			}
			if err := (DeleteFilesRequest{AccountID: 1, FileIDs: []string{tc.fileID}}).Validate(); err != nil {
				t.Fatalf("DeleteFilesRequest.Validate(%q) error = %v", tc.fileID, err)
			}
			for _, dest := range []string{"0", "/", "/ ", "/dest", "/movies/foo..bar"} {
				if err := (MoveFilesRequest{AccountID: 1, FileIDs: []string{tc.fileID}, TargetParentID: dest}).Validate(); err != nil {
					t.Fatalf("MoveFilesRequest.Validate(%q -> %q) error = %v", tc.fileID, dest, err)
				}
				if err := (CopyFilesRequest{AccountID: 1, FileIDs: []string{tc.fileID}, TargetParentID: dest}).Validate(); err != nil {
					t.Fatalf("CopyFilesRequest.Validate(%q -> %q) error = %v", tc.fileID, dest, err)
				}
			}
		})
	}
}

func TestFileTransferRequestTargetParentIDDotSegments(t *testing.T) {
	invalidTargets := []struct {
		name   string
		target string
	}{
		{name: "dot", target: "."},
		{name: "dotdot", target: ".."},
		{name: "slash_dot", target: "/."},
		{name: "slash_dotdot", target: "/.."},
		{name: "nested_dot", target: "/movies/."},
		{name: "nested_dotdot", target: "/movies/sub/.."},
		{name: "mid_dot", target: "/movies/./dest"},
		{name: "mid_dotdot", target: "/movies/../dest"},
		{name: "backslash_dotdot", target: `\movies\sub\..`},
		{name: "backslash_dot", target: `\movies\.`},
	}

	for _, tc := range invalidTargets {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			for _, req := range []struct {
				op  string
				err error
			}{
				{op: "move", err: (MoveFilesRequest{AccountID: 1, FileIDs: []string{"12345"}, TargetParentID: tc.target}).Validate()},
				{op: "copy", err: (CopyFilesRequest{AccountID: 1, FileIDs: []string{"12345"}, TargetParentID: tc.target}).Validate()},
			} {
				if req.err == nil {
					t.Fatalf("%s Validate(target=%q) = nil, want error", req.op, tc.target)
				}
				vErr, ok := errors.AsType[validation.Error](req.err)
				if !ok || vErr.Field != "target_parent_id" || vErr.Message != "目标目录路径无效" {
					t.Fatalf("%s Validate(target=%q) err = %#v, want target_parent_id validation error", req.op, tc.target, req.err)
				}
			}
		})
	}

	validTargets := []struct {
		name   string
		target string
	}{
		{name: "root_115_zero", target: "0"},
		{name: "root_slash", target: "/"},
		{name: "literal_space_dir", target: "/ "},
		{name: "double_dots_in_name", target: "/movies/foo..bar"},
		{name: "single_dot_in_name", target: "/movies/a.b"},
		{name: "hidden_dir", target: "/movies/.hidden"},
		{name: "comma_dir", target: "/Movies/Good, Bad"},
		{name: "numeric_115_dir", target: "12345"},
	}

	for _, tc := range validTargets {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			if err := (MoveFilesRequest{AccountID: 1, FileIDs: []string{"12345"}, TargetParentID: tc.target}).Validate(); err != nil {
				t.Fatalf("MoveFilesRequest.Validate(target=%q) error = %v", tc.target, err)
			}
			if err := (CopyFilesRequest{AccountID: 1, FileIDs: []string{"12345"}, TargetParentID: tc.target}).Validate(); err != nil {
				t.Fatalf("CopyFilesRequest.Validate(target=%q) error = %v", tc.target, err)
			}
		})
	}
}

func TestFNPathRequestValidate(t *testing.T) {
	strPtr := func(value string) *string { return &value }

	if err := (FNPathRequest{}).Validate(); err == nil {
		t.Fatal("FNPathRequest{Path: nil}.Validate() = nil, want error")
	} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "path" || vErr.Message != "不能为空" {
		t.Fatalf("FNPathRequest{Path: nil}.Validate() err = %#v, want path validation error", err)
	}

	for _, tc := range []struct {
		name  string
		value string
	}{
		{name: "explicit_empty_clears_allowlist", value: ""},
		{name: "whitespace_only_allowed_for_controller_cleaning", value: "   "},
		{name: "single_path", value: "/vol1/media"},
		{name: "colon_separated_paths", value: "/vol1/media:/vol2/movies"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := (FNPathRequest{Path: strPtr(tc.value)}).Validate(); err != nil {
				t.Fatalf("FNPathRequest{Path: %q}.Validate() error = %v", tc.value, err)
			}
		})
	}
}
