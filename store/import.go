package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// ImportSQLiteTables копирует таблицы из файлов .db в указанном каталоге
// в tmp.db в текущем рабочем каталоге. Пустой dir означает текущий каталог.
// Ошибки отдельных источников и таблиц записываются в лог, и импорт продолжается.
func ImportSQLiteTables(dir string) error {
	if dir == "" {
		dir = "."
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read import directory %q: %w", dir, err)
	}
	target, err := filepath.Abs(defaultAnalysisDBPath)
	if err != nil {
		return err
	}
	if _, err := AnalysisDBExists(); err != nil {
		return fmt.Errorf("check import destination: %w", err)
	}

	db, err := sql.Open("sqlite", sqliteFileURI(target, "rwc"))
	if err != nil {
		return fmt.Errorf("open import destination %q: %w", target, err)
	}
	defer db.Close()
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("connect to import destination %q: %w", target, err)
	}
	defer conn.Close()
	// Keep dirty pages and temporary data eligible to spill to disk. Foreign
	// keys remain in the schema and may reference tables imported later.
	if _, err := conn.ExecContext(ctx, `PRAGMA main.cache_size = -8192;
		PRAGMA temp_store = FILE;
		PRAGMA foreign_keys = OFF;`); err != nil {
		return fmt.Errorf("configure import connection: %w", err)
	}
	targetInfo, err := os.Stat(target)
	if err != nil {
		return fmt.Errorf("stat import destination %q: %w", target, err)
	}

	for _, entry := range entries {
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".db") {
			continue
		}
		source := filepath.Join(dir, entry.Name())
		info, err := os.Stat(source)
		if err != nil {
			slog.Warn("SQLite database skipped", "database", source, "error", err)
			continue
		}
		if !info.Mode().IsRegular() || os.SameFile(targetInfo, info) {
			continue
		}
		if _, err := conn.ExecContext(ctx, `ATTACH DATABASE ? AS source`, sqliteFileURI(source, "ro")); err != nil {
			slog.Warn("SQLite database skipped", "database", source, "error", err)
			continue
		}
		if err := importAttachedSQLiteTables(ctx, conn, source); err != nil {
			slog.Warn("Cannot import SQLite database", "database", source, "error", err)
		}
		if _, err := conn.ExecContext(ctx, `DETACH DATABASE source`); err != nil {
			return fmt.Errorf("detach import source %q: %w", source, err)
		}
	}
	return nil
}

type sqliteQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func sqliteQueryStrings(ctx context.Context, db sqliteQueryer, query string, args ...any) ([]string, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var values []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, rows.Err()
}

func importAttachedSQLiteTables(ctx context.Context, conn *sql.Conn, source string) error {
	if _, err := conn.ExecContext(ctx, `PRAGMA source.cache_size = -8192`); err != nil {
		return err
	}
	names, err := sqliteQueryStrings(ctx, conn, `SELECT name FROM pragma_table_list
		WHERE "schema" = 'source' AND type IN ('table', 'virtual')
		AND substr(name, 1, 7) <> 'sqlite_' COLLATE NOCASE ORDER BY name`)
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := importSQLiteTable(ctx, conn, name); err != nil {
			slog.Warn("Cannot import SQLite table", "database", source, "table", name, "error", err)
		}
	}
	return nil
}

type sqliteTableDefinition struct {
	createSQL    string
	kind         string
	withoutRowID bool
}

func sqliteSourceTable(ctx context.Context, tx *sql.Tx, name string) (sqliteTableDefinition, error) {
	var table sqliteTableDefinition
	err := tx.QueryRowContext(ctx, `SELECT s.sql, t.type, t.wr
		FROM source.sqlite_schema AS s JOIN pragma_table_list(?) AS t ON t.name = s.name
		WHERE t."schema" = 'source' AND s.type = 'table' AND s.name = ?`, name, name).
		Scan(&table.createSQL, &table.kind, &table.withoutRowID)
	return table, err
}

func requireNewSQLiteTable(ctx context.Context, tx *sql.Tx, name string) error {
	var kind string
	err := tx.QueryRowContext(ctx, `SELECT type FROM main.sqlite_schema
		WHERE name = ? COLLATE NOCASE AND type IN ('table', 'view', 'index')`, name).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("%s %q already exists in %s", kind, name, defaultAnalysisDBPath)
}

func importSQLiteTable(ctx context.Context, conn *sql.Conn, name string) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := requireNewSQLiteTable(ctx, tx, name); err != nil {
		return err
	}
	table, err := sqliteSourceTable(ctx, tx, name)
	if err != nil {
		return fmt.Errorf("read table definition: %w", err)
	}
	if table.kind == "virtual" {
		if err := importSQLiteVirtualTable(ctx, tx, name, table.createSQL); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, table.createSQL); err != nil {
			return fmt.Errorf("create table: %w", err)
		}
		if err := copySQLiteTableRows(ctx, tx, name, table.withoutRowID); err != nil {
			return fmt.Errorf("copy rows: %w", err)
		}
		if err := copySQLiteSequence(ctx, tx, name); err != nil {
			return fmt.Errorf("copy AUTOINCREMENT sequence: %w", err)
		}
	}

	// Create triggers after loading the rows so they only fire on later writes.
	definitions, err := sqliteQueryStrings(ctx, tx, `SELECT sql FROM source.sqlite_schema
		WHERE tbl_name = ? AND type IN ('index', 'trigger') AND sql IS NOT NULL ORDER BY type, rowid`, name)
	if err != nil {
		return fmt.Errorf("read indexes and triggers: %w", err)
	}
	for _, definition := range definitions {
		if _, err := tx.ExecContext(ctx, definition); err != nil {
			return fmt.Errorf("create index or trigger: %w", err)
		}
	}
	return tx.Commit()
}

func importSQLiteVirtualTable(ctx context.Context, tx *sql.Tx, name, createSQL string) error {
	// SQLite names a shadow table after its virtual table plus a single suffix.
	shadows, err := sqliteQueryStrings(ctx, tx, `SELECT name FROM pragma_table_list
		WHERE "schema" = 'source' AND type = 'shadow'
		AND substr(name, 1, length(?) + 1) = ? || '_' COLLATE NOCASE
		AND instr(substr(name, length(?) + 2), '_') = 0`, name, name, name)
	if err != nil {
		return err
	}
	for _, shadow := range shadows {
		if err := requireNewSQLiteTable(ctx, tx, shadow); err != nil {
			return fmt.Errorf("check shadow table: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, createSQL); err != nil {
		return fmt.Errorf("create virtual table: %w", err)
	}
	for _, shadow := range shadows {
		table, err := sqliteSourceTable(ctx, tx, shadow)
		if err != nil {
			return fmt.Errorf("read shadow table %q: %w", shadow, err)
		}
		// Modules can create shadow tables either during CREATE or on first use.
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM main.sqlite_schema
			WHERE type = 'table' AND name = ? COLLATE NOCASE)`, shadow).Scan(&exists); err != nil {
			return err
		}
		if exists {
			_, err = tx.ExecContext(ctx, `DELETE FROM main.`+sqliteIdentifier(shadow))
		} else {
			_, err = tx.ExecContext(ctx, table.createSQL)
		}
		if err != nil {
			return fmt.Errorf("initialize shadow table %q: %w", shadow, err)
		}
		if err := copySQLiteTableRows(ctx, tx, shadow, table.withoutRowID); err != nil {
			return fmt.Errorf("copy shadow table %q: %w", shadow, err)
		}
	}
	return nil
}

func copySQLiteTableRows(ctx context.Context, tx *sql.Tx, name string, withoutRowID bool) error {
	rows, err := tx.QueryContext(ctx, `SELECT name, hidden FROM pragma_table_xinfo(?, 'source') ORDER BY cid`, name)
	if err != nil {
		return err
	}
	defer rows.Close()
	var columns []string
	columnNames := make(map[string]bool)
	for rows.Next() {
		var column string
		var hidden int
		if err := rows.Scan(&column, &hidden); err != nil {
			return err
		}
		columnNames[strings.ToLower(column)] = true
		if hidden == 0 {
			columns = append(columns, sqliteIdentifier(column))
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !withoutRowID {
		for _, alias := range []string{"rowid", "_rowid_", "oid"} {
			if !columnNames[alias] {
				columns = append(columns, sqliteIdentifier(alias))
				break
			}
		}
	}
	columnList := strings.Join(columns, ", ")
	identifier := sqliteIdentifier(name)
	_, err = tx.ExecContext(ctx, `INSERT OR ABORT INTO main.`+identifier+` (`+columnList+`)
		SELECT `+columnList+` FROM source.`+identifier)
	return err
}

func copySQLiteSequence(ctx context.Context, tx *sql.Tx, name string) error {
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM source.sqlite_schema WHERE name = 'sqlite_sequence')`).Scan(&exists)
	if err != nil || !exists {
		return err
	}
	var sequence any
	err = tx.QueryRowContext(ctx, `SELECT seq FROM source.sqlite_sequence WHERE name = ?`, name).Scan(&sequence)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM main.sqlite_sequence WHERE name = ?`, name); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO main.sqlite_sequence (name, seq) VALUES (?, ?)`, name, sequence)
	return err
}

func sqliteIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
