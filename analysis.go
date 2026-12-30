package onectechcommon

import (
	"errors"
	"os"
	"runtime"
	"runtime/pprof"
	"time"

	agg "github.com/sdf1979/onectech-common/aggregator"
	"github.com/sdf1979/onectech-common/techlog"
)

// DefaultQueryDurationUS — минимальная длительность запроса в микросекундах по умолчанию.
const DefaultQueryDurationUS int64 = 500000

type dblockState struct {
	excp *EventLog
	db   *EventLog
	call *EventLog
}

type Analysis struct {
	normalizer *QueryNormalizer
	store      *Store
	keepDB     bool

	minQueryDurationUS int64

	timeStart time.Time
	timeEnd   time.Time

	dblockUserEvent map[ThreadSessionKey]*dblockState
}

func NewAnalysis() *Analysis {
	store := NewStore()
	if err := store.OpenNew(); err != nil {
		panic(err)
	}
	store.nodeTdeadlock = NewNode(&agg.TransactionCounter{})
	store.nodeDblock = NewNode(&agg.TransactionCounter{})
	store.nodeDbdeadlock = NewNode(&agg.TransactionCounter{})
	return newAnalysis(store)
}

func NewAnalysisDB() *Analysis {
	return NewAnalysisDBWithMinQueryDurationUS(DefaultQueryDurationUS)
}

// NewAnalysisDBWithMinQueryDurationUS строит отчёт по готовой базе с заданным порогом длительности запросов.
func NewAnalysisDBWithMinQueryDurationUS(durationUS int64) *Analysis {
	store := NewStore()
	if err := store.Open(); err != nil {
		panic(err)
	}
	defer store.Close()
	a := newAnalysis(store)
	a.SetMinQueryDurationUS(durationUS)
	a.analyzeStore()
	return a
}

func newAnalysis(store *Store) *Analysis {
	return &Analysis{
		normalizer: NewQueryNormalizer(),

		store:              store,
		minQueryDurationUS: DefaultQueryDurationUS,

		dblockUserEvent: make(map[ThreadSessionKey]*dblockState),
	}
}

// SetMinQueryDurationUS задаёт нижнюю границу длительности запросов в микросекундах.
func (a *Analysis) SetMinQueryDurationUS(durationUS int64) {
	a.minQueryDurationUS = durationUS
}

// SetKeepDB задаёт, сохранять ли файл базы после Process.
func (a *Analysis) SetKeepDB(keep bool) {
	a.keepDB = keep
}

// ImportSQLiteTables импортирует таблицы из файлов .db в каталоге dir в tmp.db.
func (*Analysis) ImportSQLiteTables(dir string) error {
	return ImportSQLiteTables(dir)
}

func (a *Analysis) Process(out <-chan *EventLog) {
	if a.store.sqlite.ReadOnly() {
		panic("cannot process log events in an analysis loaded from a database")
	}
	for event := range out {
		key := event.ThreadSessionKey()
		a.updateTime(event)
		a.processEvent(key, event)
	}
	a.finalize()
}

func (a *Analysis) Ttimeout() *Node {
	return a.store.node
}

func (a *Analysis) Tdeadlock() *Node {
	return a.store.nodeTdeadlock
}

func (a *Analysis) Dblock() *Node {
	return a.store.nodeDblock
}

func (a *Analysis) Dbdeadlock() *Node {
	return a.store.nodeDbdeadlock
}

func (a *Analysis) Call() *Node {
	return a.store.nodeCall
}

func (a *Analysis) DbQuery() *Node {
	return a.store.nodeQuery
}

func (a *Analysis) Excp() *Node {
	return a.store.nodeException
}

// ExceptionsWithContext возвращает исключения с собственным или найденным контекстом.
func (a *Analysis) ExceptionsWithContext() *Node {
	return a.store.exceptionsWithContext
}

// ExceptionsWithoutContext возвращает исключения, для которых контекст не найден.
func (a *Analysis) ExceptionsWithoutContext() *Node {
	return a.store.exceptionsWithoutContext
}

// HasExceptionLevels сообщает, есть ли в отчёте группировка по level.
func (a *Analysis) HasExceptionLevels() bool {
	return a.store.hasExceptionLevels
}

func (a *Analysis) TimeStart() time.Time {
	return a.timeStart
}

func (a *Analysis) TimeEnd() time.Time {
	return a.timeEnd
}

func (a *Analysis) updateTime(event *EventLog) {
	t := event.Time()
	if a.timeStart.IsZero() || a.timeStart.After(t) {
		a.timeStart = t
	}
	if a.timeEnd.IsZero() || a.timeEnd.Before(t) {
		a.timeEnd = t
	}
}

func (a *Analysis) processEvent(key ThreadSessionKey, event *EventLog) {
	switch event.Name() {
	case techlog.CALL:
		a.store.SaveEvent(event)
		a.handleCall(key, event)
	case techlog.CONTEXT, "CONTEXT":
		a.store.SaveEvent(event)
		a.handleDblockContext(key, event)
	case techlog.EXCP, techlog.TDEADLOCK, techlog.TTIMEOUT, techlog.TLOCK, techlog.SDBL:
		a.store.SaveEvent(event)
	case techlog.DBMSSQL, techlog.DBPOSTGRS:
		a.store.SaveEvent(event)
		if state, ok := a.dblockUserEvent[key]; ok && event.Duration() >= a.minQueryDurationUS {
			state.db = event
		}
	}
}

func (a *Analysis) handleCall(key ThreadSessionKey, event *EventLog) {
	state, ok := a.dblockUserEvent[key]
	if !ok {
		return
	}

	ib := event.Value(techlog.P_PROCESS_NAME)
	context := event.Context()
	retExcp := event.Value(techlog.RET_EXCP)

	if ContainsAny(retExcp, techlog.DB_LOCK_MSSQL, techlog.DB_LOCK_POSTGRS) {
		if context != "" {
			sql := state.db.Value(techlog.SQL)
			digest := a.normalizer.Digest(sql, state.db.Name())
			a.insertDblock(ib, retExcp, digest, context)
			delete(a.dblockUserEvent, key)
		} else {
			state.call = event
		}
		return
	}

	if context == "" {
		context = state.excp.Context()
	}
	if context == "" {
		context = state.db.Context()
	}

	retExcp = state.excp.Descr()
	a.insertDblock(ib, retExcp, "Request text not found", context)
	delete(a.dblockUserEvent, key)
}

func (a *Analysis) handleDblockContext(key ThreadSessionKey, event *EventLog) {
	state, ok := a.dblockUserEvent[key]
	if !ok {
		return
	}

	context := event.Context()
	ib := event.Value(techlog.P_PROCESS_NAME)
	retExcp := TrimQuotedString(state.call.Value(techlog.RET_EXCP))
	sql := state.db.Value(techlog.SQL)
	digest := a.normalizer.Digest(sql, state.db.Name())

	a.insertDblock(ib, retExcp, digest, context)
	delete(a.dblockUserEvent, key)
}

func (a *Analysis) insertDblock(ib, retExcp, digest, context string) {
	a.store.nodeDblock.Insert([]string{ib, retExcp, digest, context}, agg.UpdateContext{Count: 1})
}

func (a *Analysis) finalize() {
	writeHeapProfileBeforeClose()
	if err := a.store.sqlite.SavePeriod(a.timeStart, a.timeEnd); err != nil {
		defLog.Errf("Ошибка сохранения периода анализа: %v", err)
	}
	a.store.Close()
	a.store.Open()
	a.analyzeStore()
	a.store.Close()
	if a.keepDB {
		return
	}
	if err := a.store.RemoveFile(); err != nil {
		defLog.Errf("%v", err)
	}
}

func (a *Analysis) analyzeStore() {
	start, end, err := a.store.sqlite.Period()
	if err != nil {
		defLog.Errf("Ошибка чтения периода анализа: %v", err)
	}
	a.timeStart, a.timeEnd = start, end
	if err := a.store.ExceptionAnalysis(); err != nil {
		defLog.Errf("Ошибка анализа исключений: %v", err)
	}
	if err := a.store.CallAnalysis(); err != nil {
		defLog.Errf("Ошибка анализа вызовов сервера: %v", err)
	}
	if err := a.store.QueryAnalysis(a.minQueryDurationUS); err != nil {
		defLog.Errf("Ошибка анализа запросов СУБД: %v", err)
	}
	a.store.TtimeoutAnalysis()
	a.store.TdeadlockAnalysis()
	a.store.DblockAnalysis()
	a.store.DbdeadlockAnalysis()
}

func writeHeapProfileBeforeClose() {
	if os.Getenv("PPROF_ENABLED") != "1" {
		return
	}

	const profileName = "mem-before-close.prof"
	file, err := os.Create(profileName)
	if err != nil {
		defLog.Errf("Error creating %s: %v", profileName, err)
		return
	}

	runtime.GC()
	writeErr := pprof.WriteHeapProfile(file)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		defLog.Errf("Error writing %s: %v", profileName, err)
	}
}
