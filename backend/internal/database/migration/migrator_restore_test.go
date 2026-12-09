package migration

import (
	"strings"
	"testing"
)

func TestBuildRepairSequencesPostgresSQL(t *testing.T) {
	t.Run("empty targets returns empty SQL", func(t *testing.T) {
		sqlText, err := buildRepairSequencesPostgresSQL(nil)
		if err != nil || sqlText != "" {
			t.Fatalf("got sql=%q err=%v, want empty and nil", sqlText, err)
		}
	})

	t.Run("merges multiple tables into single DO block", func(t *testing.T) {
		sqlText, err := buildRepairSequencesPostgresSQL([]postgresSequenceTarget{
			{tableName: "users", columnName: "id"},
			{tableName: "sync_files", columnName: "id"},
			{tableName: "api_keys", columnName: "id"},
		})
		if err != nil {
			t.Fatalf("生成 SQL 失败：%v", err)
		}
		for _, want := range []string{
			"DO $qms_seq_repair$",
			"('users', 'id')",
			"('sync_files', 'id')",
			"('api_keys', 'id')",
			"LOCK TABLE %I IN SHARE ROW EXCLUSIVE MODE",
			"pg_get_serial_sequence(format('%I', rec.t_name), rec.c_name)::regclass",
			"ALTER SEQUENCE %s RESTART WITH %s",
			"PERFORM nextval(fq_seq::regclass)",
			"END\n$qms_seq_repair$;",
		} {
			if !strings.Contains(sqlText, want) {
				t.Errorf("生成的 DO 块缺少关键片段 %q：\n%s", want, sqlText)
			}
		}
		if got := strings.Count(sqlText, "DO "); got != 1 {
			t.Fatalf("期望合并为 1 个 DO 块，实际数量 = %d", got)
		}
	})

	t.Run("escapes quotes and avoids dollar tag collision", func(t *testing.T) {
		sqlText, err := buildRepairSequencesPostgresSQL([]postgresSequenceTarget{
			{tableName: "it's_table", columnName: "id"},
			{tableName: "t$qms_seq_repair$", columnName: "id"},
		})
		if err != nil {
			t.Fatalf("合法特殊标识符生成失败：%v", err)
		}
		if !strings.Contains(sqlText, "('it''s_table', 'id')") {
			t.Fatalf("单引号未正确转义：\n%s", sqlText)
		}
		if !strings.HasPrefix(sqlText, "DO $qms_seq_repair_0$\n") || !strings.HasSuffix(sqlText, "\n$qms_seq_repair_0$;") {
			t.Fatalf("存在 tag 冲突时未切换 dollar-quote 分隔符：\n%s", sqlText)
		}
	})

	t.Run("rejects unsafe identifiers", func(t *testing.T) {
		invalidCases := []postgresSequenceTarget{
			{tableName: "", columnName: "id"},
			{tableName: "users", columnName: ""},
			{tableName: "users; DROP TABLE users", columnName: "id"},
			{tableName: "users", columnName: "id\nSELECT 1"},
			{tableName: "users\x00", columnName: "id"},
			{tableName: strings.Repeat("a", 64), columnName: "id"},
		}
		for _, tc := range invalidCases {
			if sqlText, err := buildRepairSequencesPostgresSQL([]postgresSequenceTarget{tc}); err == nil {
				t.Errorf("非法标识符 %+v 未被拒绝，生成了：%s", tc, sqlText)
			}
		}
	})
}
