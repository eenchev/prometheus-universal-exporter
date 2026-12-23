//go:build (linux || darwin) && (!select_request_types || (request_type_http && request_type_sql))

package exporter

import (
	"net"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
	"github.com/jackc/pgx/v5/pgproto3"
)

func init() {
	budgetKinds = append(budgetKinds, func(t *testing.T) []*budgetKind {
		t.Helper()
		return []*budgetKind{{
			name: "sql", few: 2, held: newHeldAnswers(), byRelay: true,
			request: "type: sql\n      driver: postgres\n      username: metrics\n      statement: SELECT v\n      denied_targets: [192.0.2.REV]",
			metric:  "expression: .[0].v | tonumber", series: "sql_value 7", server: testutil.NewTCPStub(t, budgetPostgres).Addr,
		}}
	})
}

// budgetPostgres is a PostgreSQL server that takes any login and answers
// every query with one row, v 7, and every statement of a transaction.
func budgetPostgres(conn net.Conn) {
	backend := pgproto3.NewBackend(conn, conn)
	if _, err := backend.ReceiveStartupMessage(); err != nil {
		return
	}
	backend.Send(&pgproto3.AuthenticationOk{})
	backend.Send(&pgproto3.BackendKeyData{ProcessID: 1, SecretKey: []byte{1, 2, 3, 4}})
	status := byte('I')
	backend.Send(&pgproto3.ReadyForQuery{TxStatus: status})
	for backend.Flush() == nil {
		message, err := backend.Receive()
		if err != nil {
			return
		}
		switch m := message.(type) {
		case *pgproto3.Query:
			// begin, SET LOCAL and the transaction's end.
			switch {
			case len(m.String) >= 5 && m.String[:5] == "begin":
				status = 'T'
			case m.String == "commit" || m.String == "rollback":
				status = 'I'
			}
			backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("OK")})
			backend.Send(&pgproto3.ReadyForQuery{TxStatus: status})
		case *pgproto3.Parse:
			backend.Send(&pgproto3.ParseComplete{})
		case *pgproto3.Describe:
			if m.ObjectType == 'S' {
				backend.Send(&pgproto3.ParameterDescription{})
			}
			backend.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{{Name: []byte("v"), DataTypeOID: 25, DataTypeSize: -1, TypeModifier: -1}}})
		case *pgproto3.Bind:
			backend.Send(&pgproto3.BindComplete{})
		case *pgproto3.Execute:
			backend.Send(&pgproto3.DataRow{Values: [][]byte{[]byte("7")}})
			backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
		case *pgproto3.Sync:
			backend.Send(&pgproto3.ReadyForQuery{TxStatus: status})
		case *pgproto3.Terminate:
			return
		}
	}
}
