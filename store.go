package onectechcommon

import (
	"database/sql"

	agg "github.com/sdf1979/onectech-common/aggregator"
	"github.com/sdf1979/onectech-common/store"
)

type Store struct {
	sqlite        store.Store
	node          *Node
	nodeTdeadlock *Node
}

func NewStore() *Store {
	return &Store{sqlite: store.New(TrimQuotedString, NewQueryNormalizer().Digest)}
}

// AnalysisDBExists проверяет наличие файла базы анализа в рабочем каталоге.
func AnalysisDBExists() (bool, error) {
	return store.AnalysisDBExists()
}

// ImportSQLiteTables копирует таблицы из файлов .db в указанном каталоге
// в tmp.db в текущем рабочем каталоге. Пустой dir означает текущий каталог.
// Ошибки отдельных источников и таблиц записываются в лог, и импорт продолжается.
func ImportSQLiteTables(dir string) error {
	return store.ImportSQLiteTables(dir)
}

func (s *Store) OpenNew() error {
	return s.sqlite.OpenNew()
}

func (s *Store) Open() error {
	return s.sqlite.Open()
}

func (s *Store) Close() {
	s.sqlite.Close(logStoreError)
}

// RemoveFile удаляет файл базы после закрытия соединения.
func (s *Store) RemoveFile() error {
	return s.sqlite.RemoveFile()
}

func (s *Store) SaveEvent(event *EventLog) {
	s.sqlite.SaveEvent(event, logStoreError)
}

func (s *Store) TtimeoutAnalysis() error {
	s.node = NewNode(&agg.TransactionCounter{})
	return s.sqlite.TtimeoutAnalysisWithDuration(s.node.addLock)
}

func (s *Store) TdeadlockAnalysis() error {
	s.nodeTdeadlock = NewNode(&agg.TransactionCounter{})
	return s.sqlite.TdeadlockAnalysisWithDuration(s.nodeTdeadlock.addLock)
}

func (s *Store) DblockAnalysis(node *Node) error {
	return s.sqlite.DblockAnalysis(node.addLock)
}

func (n *Node) addLock(path []string, duration sql.NullInt64) {
	update := agg.UpdateContext{Count: 1}
	if duration.Valid {
		update.Duration = duration.Int64
		update.DurationCount = 1
	}
	n.Insert(path, update)
}

func logStoreError(format string, args ...any) {
	defLog.Errf(format, args...)
}
