package onectechcommon

import (
	"database/sql"

	agg "github.com/sdf1979/onectech-common/aggregator"
	"github.com/sdf1979/onectech-common/store"
)

type Store struct {
	sqlite                   store.Store
	node                     *Node
	nodeTdeadlock            *Node
	nodeDblock               *Node
	nodeDbdeadlock           *Node
	nodeQuery                *Node
	nodeCall                 *Node
	nodeException            *Node
	exceptionsWithContext    *Node
	exceptionsWithoutContext *Node
	hasExceptionLevels       bool
}

func NewStore() *Store {
	return &Store{
		sqlite:                   store.New(TrimQuotedString, NewQueryNormalizer().Digest),
		nodeQuery:                NewNode(&agg.DurationCounter{}),
		nodeCall:                 NewNode(&agg.CallCounter{}),
		nodeException:            NewNode(&agg.Counter{}),
		exceptionsWithContext:    NewNode(&agg.Counter{}),
		exceptionsWithoutContext: NewNode(&agg.Counter{}),
	}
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

// CallAnalysis строит дерево серверных вызовов по сохранённым событиям.
func (s *Store) CallAnalysis() error {
	node := NewNode(&agg.CallCounter{})
	err := s.sqlite.CallAnalysis(func(path []string, count, duration, cpuTime, memoryPeak int64) {
		node.Insert(path, agg.UpdateContext{
			Count:      count,
			Duration:   duration,
			CpuTime:    cpuTime,
			MemoryPeak: memoryPeak,
		})
	})
	if err != nil {
		return err
	}
	node.Calculate()
	s.nodeCall = node
	return nil
}

// QueryAnalysis строит дерево запросов с длительностью от minDurationUS включительно.
func (s *Store) QueryAnalysis(minDurationUS int64) error {
	node := NewNode(&agg.DurationCounter{})
	err := s.sqlite.QueryAnalysis(minDurationUS, func(path []string, count, duration, rows int64) {
		node.Insert(path, agg.UpdateContext{Count: count, Duration: duration, Rows: rows})
	})
	if err != nil {
		return err
	}
	node.Calculate()
	s.nodeQuery = node
	return nil
}

// ExceptionAnalysis строит отчёты по сохранённым событиям EXCP.
func (s *Store) ExceptionAnalysis() error {
	all := NewNode(&agg.Counter{})
	withContext := NewNode(&agg.Counter{})
	withoutContext := NewNode(&agg.Counter{})
	hasLevels := false
	err := s.sqlite.ExceptionGroups(func(path []string, context, descr string, count int64, remainder bool) {
		hasLevels = len(path) == 3
		update := agg.UpdateContext{Count: count}
		if context == "" {
			withoutContext.insertException(path, context, descr, update, remainder)
			context = "Без контекста"
		} else {
			withContext.insertException(path, context, descr, update, remainder)
		}
		all.insertException(path, context, descr, update, remainder)
	})
	if err != nil {
		return err
	}
	s.nodeException = all
	s.exceptionsWithContext = withContext
	s.exceptionsWithoutContext = withoutContext
	s.hasExceptionLevels = hasLevels
	return nil
}

func (s *Store) TtimeoutAnalysis() error {
	s.node = NewNode(&agg.TransactionCounter{})
	return s.sqlite.TtimeoutAnalysisWithDuration(s.node.addLock)
}

func (s *Store) TdeadlockAnalysis() error {
	s.nodeTdeadlock = NewNode(&agg.TransactionCounter{})
	return s.sqlite.TdeadlockAnalysisWithDuration(s.nodeTdeadlock.addLock)
}

func (s *Store) DblockAnalysis() error {
	s.nodeDblock = NewNode(&agg.TransactionCounter{})
	return s.sqlite.DblockAnalysis(s.nodeDblock.addLock)
}

func (s *Store) DbdeadlockAnalysis() error {
	s.nodeDbdeadlock = NewNode(&agg.TransactionCounter{})
	return s.sqlite.DbdeadlockAnalysis(s.nodeDbdeadlock.addLock)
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
