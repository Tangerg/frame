package sqlite

import (
	"errors"
	"fmt"
	"strings"

	modernc "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

type policy interface {
	authorize(action modernc.AuthorizerActionCode, first, second, database, source string) modernc.AuthorizerReturnCode
	// SQLite itself only says "not authorized".
	rule() string
}

func explainRefusal(p policy, err error) error {
	failure, ok := errors.AsType[*modernc.Error](err)
	if !ok || failure.Code()&primaryResultMask != sqlite3.SQLITE_AUTH {
		return err
	}
	return fmt.Errorf("%s: %w", p.rule(), err)
}

func statementError(index int, statement string, err error) error {
	return fmt.Errorf("statement %d, %.60q: %w", index+1, strings.TrimSpace(statement), err)
}

type statementPolicy uint8

const (
	transactionStatements statementPolicy = iota
	readStatements
)

type pragmaName string

const (
	pragmaDatabaseList      pragmaName = "database_list"
	pragmaTableList         pragmaName = "table_list"
	pragmaTableInfo         pragmaName = "table_info"
	pragmaTableExtendedInfo pragmaName = "table_xinfo"
	pragmaIndexList         pragmaName = "index_list"
	pragmaIndexInfo         pragmaName = "index_info"
	pragmaIndexExtendedInfo pragmaName = "index_xinfo"
	pragmaForeignKeyList    pragmaName = "foreign_key_list"
	pragmaCollationList     pragmaName = "collation_list"
	pragmaCompileOptions    pragmaName = "compile_options"
	pragmaFunctionList      pragmaName = "function_list"
	pragmaModuleList        pragmaName = "module_list"
	pragmaPragmaList        pragmaName = "pragma_list"
)

// A PRAGMA can change a setting even with an empty argument, so only those that
// never set anything are allowed.
func (p statementPolicy) authorize(action modernc.AuthorizerActionCode, first, _, _, _ string) modernc.AuthorizerReturnCode {
	switch action {
	case modernc.AuthTransaction, modernc.AuthSavepoint, modernc.AuthAttach, modernc.AuthDetach:
		return modernc.AuthorizerDeny
	case modernc.AuthPragma:
		if pragmaName(first).inspectionOnly() {
			return modernc.AuthorizerOK
		}
		return modernc.AuthorizerDeny
	case modernc.AuthRead, modernc.AuthSelect, modernc.AuthFunction, modernc.AuthRecursive:
		return modernc.AuthorizerOK
	default:
		if p == readStatements {
			return modernc.AuthorizerDeny
		}
		return modernc.AuthorizerOK
	}
}

func (p statementPolicy) rule() string {
	if p == readStatements {
		return "only reads are possible here"
	}
	return "a callback cannot control transactions, attach databases or change settings"
}

func (name pragmaName) inspectionOnly() bool {
	switch pragmaName(sqliteIdentifier(string(name))) {
	case pragmaDatabaseList, pragmaTableList, pragmaTableInfo, pragmaTableExtendedInfo,
		pragmaIndexList, pragmaIndexInfo, pragmaIndexExtendedInfo, pragmaForeignKeyList,
		pragmaCollationList, pragmaCompileOptions, pragmaFunctionList, pragmaModuleList, pragmaPragmaList:
		return true
	default:
		return false
	}
}
