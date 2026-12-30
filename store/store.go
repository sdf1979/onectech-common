package store

import (
	"database/sql"
	"errors"
	"fmt"
	"hash/crc64"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

const defaultAnalysisDBPath = "tmp.db"

// Store holds the SQLite connection and the state for batched event writes.
type Store struct {
	db               *sql.DB
	dbPath           string
	dbOpen           bool
	readOnly         bool
	tx               *sql.Tx
	crc64Table       *crc64.Table
	cache            map[int64]string
	cacheQuery       map[int64]string
	trimQuotedString func(string) string
	normalizeQuery   func(string, string) string
	batchSize        int64
	countSave        int64
	callEventID      int64

	txOpen              bool
	stmtInsertString    *sql.Stmt
	stmtInsertQueryHash *sql.Stmt
	stmtInsertQuery     *sql.Stmt
	stmtInsertCall      *sql.Stmt
	stmtInsertContext   *sql.Stmt
	stmtInsertException *sql.Stmt
	stmtInsertTtimeout  *sql.Stmt
	stmtInsertTdeadlock *sql.Stmt
	stmtInsertTlock     *sql.Stmt
	stmtInsertSdbl      *sql.Stmt
}

// New initializes storage with the log and query normalization functions.
func New(trimQuotedString func(string) string, normalizeQuery func(string, string) string) Store {
	return Store{
		crc64Table:       crc64.MakeTable(crc64.ECMA),
		cache:            make(map[int64]string),
		cacheQuery:       make(map[int64]string),
		trimQuotedString: trimQuotedString,
		normalizeQuery:   normalizeQuery,
		batchSize:        100000,
	}
}

// AnalysisDBExists проверяет наличие файла базы анализа в рабочем каталоге.
func AnalysisDBExists() (bool, error) {
	info, err := os.Stat(defaultAnalysisDBPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("%q is not a regular file", defaultAnalysisDBPath)
	}
	return true, nil
}

func (s *Store) OpenNew() error {
	if err := s.open(); err != nil {
		return fmt.Errorf("error open database: %w", err)
	}
	if err := s.initTables(); err != nil {
		return fmt.Errorf("error init tables: %w", err)
	}
	if err := s.openTran(); err != nil {
		return fmt.Errorf("error open transaction: %w", err)
	}
	s.txOpen = true
	return nil
}

func (s *Store) Open() error {
	open := s.open
	if s.readOnly {
		open = s.openReadOnly
	}
	if err := open(); err != nil {
		return fmt.Errorf("error open database: %w", err)
	}
	return nil
}

func (s *Store) ReadOnly() bool {
	return s.readOnly
}

func (s *Store) Close(logError func(string, ...any)) {
	var closeErr error

	if s.txOpen {
		s.txOpen = false
		if err := s.commitTran(logError); err != nil {
			closeErr = fmt.Errorf("commit store transaction: %w", err)
		} else if err := s.createCallIndexes(); err != nil {
			closeErr = fmt.Errorf("create call indexes: %w", err)
		}
	}

	if closeErr == nil && !s.readOnly {
		if err := s.createIndexes(); err != nil {
			closeErr = fmt.Errorf("create store indexes: %w", err)
		}
	}

	if err := s.db.Close(); err != nil {
		closeErr = errors.Join(closeErr, fmt.Errorf("close store database: %w", err))
	} else {
		s.dbOpen = false
	}

	if closeErr != nil {
		panic(closeErr)
	}
}

// RemoveFile удаляет файл базы после закрытия соединения.
func (s *Store) RemoveFile() error {
	if s.dbOpen {
		return errors.New("close store database before removing its file")
	}
	if s.dbPath == "" {
		return nil
	}
	if err := os.Remove(s.dbPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove store database: %w", err)
	}
	s.dbPath = ""
	return nil
}

func (s *Store) openReadOnly() error {
	if s.dbPath == "" {
		return errors.New("database path is empty")
	}
	path, err := filepath.Abs(s.dbPath)
	if err != nil {
		return err
	}

	db, err := sql.Open("sqlite", sqliteFileURI(path, "ro"))
	if err != nil {
		return fmt.Errorf("open %q: %w", path, err)
	}
	if err := db.Ping(); err != nil {
		return fmt.Errorf("open %q: %w", path, errors.Join(err, db.Close()))
	}

	s.db = db
	s.dbPath = path
	s.dbOpen = true
	return nil
}

func sqliteFileURI(path, mode string) string {
	uriPath := filepath.ToSlash(path)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	dsn := url.URL{Scheme: "file", Path: uriPath, RawQuery: "mode=" + mode}
	return dsn.String()
}

func (s *Store) open() error {
	path, err := filepath.Abs(defaultAnalysisDBPath)
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	s.db = db
	s.dbPath = path
	s.dbOpen = true

	_, err = db.Exec("PRAGMA synchronous = OFF")
	if err != nil {
		return err
	}
	_, err = db.Exec("PRAGMA journal_mode = OFF")
	if err != nil {
		return err
	}
	_, err = db.Exec("PRAGMA cache_size = -65536")
	if err != nil {
		return err
	}
	_, err = db.Exec("PRAGMA temp_store = MEMORY")
	if err != nil {
		return err
	}
	return nil
}
