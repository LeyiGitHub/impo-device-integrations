package ls26uplink

import (
	"database/sql"
	"testing"
)

func schemaColumn(index string, nonUnique, sequence int, column string) uplinkIndexColumn {
	return uplinkIndexColumn{name: index, nonUnique: nonUnique, sequence: sequence, column: sql.NullString{String: column, Valid: true}}
}

func TestUplinkSchemaRequiresTransactionalExactUniqueKeys(t *testing.T) {
	valid := []uplinkIndexColumn{
		schemaColumn("PRIMARY", 0, 1, "record_key"),
		schemaColumn("ix_pending", 1, 1, "scope_hash"),
		schemaColumn("ix_pending", 1, 2, "state"),
		schemaColumn("ix_pending", 1, 3, "deadline_ms"),
		schemaColumn("uq_run", 0, 1, "session_id"),
		schemaColumn("uq_run", 0, 2, "run_id"),
	}
	for _, engine := range []string{"InnoDB", "innodb"} {
		if err := validateUplinkSchema(engine, valid); err != nil {
			t.Fatalf("valid migrated schema with ordinary pending index refused: %v", err)
		}
	}
	tests := []struct {
		name   string
		engine string
		change func([]uplinkIndexColumn) []uplinkIndexColumn
	}{
		{"nontransactional_engine", "MyISAM", func(v []uplinkIndexColumn) []uplinkIndexColumn { return v }},
		{"unknown_engine", "", func(v []uplinkIndexColumn) []uplinkIndexColumn { return v }},
		{"missing_primary", "InnoDB", func(v []uplinkIndexColumn) []uplinkIndexColumn { return v[1:] }},
		{"wrong_primary_column", "InnoDB", func(v []uplinkIndexColumn) []uplinkIndexColumn { v[0].column.String = "run_id"; return v }},
		{"nonunique_primary", "InnoDB", func(v []uplinkIndexColumn) []uplinkIndexColumn { v[0].nonUnique = 1; return v }},
		{"composite_primary", "InnoDB", func(v []uplinkIndexColumn) []uplinkIndexColumn {
			return append(v[:1], append([]uplinkIndexColumn{schemaColumn("PRIMARY", 0, 2, "scope_hash")}, v[1:]...)...)
		}},
		{"missing_run_unique", "InnoDB", func(v []uplinkIndexColumn) []uplinkIndexColumn { return v[:4] }},
		{"nonunique_run_pair", "InnoDB", func(v []uplinkIndexColumn) []uplinkIndexColumn { v[4].nonUnique, v[5].nonUnique = 1, 1; return v }},
		{"reversed_run_pair", "InnoDB", func(v []uplinkIndexColumn) []uplinkIndexColumn {
			v[4].column.String, v[5].column.String = "run_id", "session_id"
			return v
		}},
		{"extra_run_unique_column", "InnoDB", func(v []uplinkIndexColumn) []uplinkIndexColumn {
			return append(v, schemaColumn("uq_run", 0, 3, "scope_hash"))
		}},
		{"prefix_primary", "InnoDB", func(v []uplinkIndexColumn) []uplinkIndexColumn {
			v[0].prefix = sql.NullInt64{Int64: 10, Valid: true}
			return v
		}},
		{"prefix_run_unique", "InnoDB", func(v []uplinkIndexColumn) []uplinkIndexColumn {
			v[5].prefix = sql.NullInt64{Int64: 10, Valid: true}
			return v
		}},
		{"expression_run_unique", "InnoDB", func(v []uplinkIndexColumn) []uplinkIndexColumn { v[5].column = sql.NullString{}; return v }},
		{"missing_run_sequence", "InnoDB", func(v []uplinkIndexColumn) []uplinkIndexColumn { v[5].sequence = 3; return v }},
		{"duplicate_run_sequence", "InnoDB", func(v []uplinkIndexColumn) []uplinkIndexColumn { v[5].sequence = 1; return v }},
		{"inconsistent_unique_flag", "InnoDB", func(v []uplinkIndexColumn) []uplinkIndexColumn { v[5].nonUnique = 1; return v }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			copy := append([]uplinkIndexColumn(nil), valid...)
			if err := validateUplinkSchema(tt.engine, tt.change(copy)); err == nil {
				t.Fatal("unsafe schema passed readiness")
			}
		})
	}
}
