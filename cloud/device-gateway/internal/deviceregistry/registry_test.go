package deviceregistry

import (
	"database/sql"
	"reflect"
	"testing"
)

func TestDecodeSecrets(t *testing.T) {
	tests := []struct {
		name    string
		raw     sql.NullString
		want    []string
		wantErr bool
	}{
		{name: "null database value"},
		{name: "JSON null", raw: sql.NullString{String: "null", Valid: true}},
		{
			name: "multiple values",
			raw:  sql.NullString{String: `[" secret-a ","secret-b","secret-a"]`, Valid: true},
			want: []string{"secret-a", "secret-b"},
		},
		{name: "empty array", raw: sql.NullString{String: `[]`, Valid: true}, wantErr: true},
		{name: "empty value", raw: sql.NullString{String: `[""]`, Valid: true}, wantErr: true},
		{name: "not an array", raw: sql.NullString{String: `"secret-a"`, Valid: true}, wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := decodeSecrets(test.raw)
			if test.wantErr {
				if err == nil {
					t.Fatal("decodeSecrets() error = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("decodeSecrets() error = %v", err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("decodeSecrets() = %#v, want %#v", got, test.want)
			}
		})
	}
}
