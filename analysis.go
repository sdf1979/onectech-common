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

type dblockState struct {
	excp *EventLog
	db   *EventLog
	call *EventLog
}

type Analysis struct {
	dblock     *Node
	call       *Node
	dbQuery    *Node
	excp       *Node
	normalizer *QueryNormalizer
	store      *Store
	keepDB     bool

	timeStart time.Time
	timeEnd   time.Time

	callUsrEvent    map[ThreadSessionKey]*EventLog
	excpUsrEvent    map[ThreadSessionKey]*EventLog
	dblockUserEvent map[ThreadSessionKey]*dblockState
}

func NewAnalysis() *Analysis {
	store := NewStore()
	if err := store.OpenNew(); err != nil {
		panic(err)
	}
	store.nodeTdeadlock = NewNode(&agg.TransactionCounter{})
	return newAnalysis(store)
}

func NewAnalysisDB() *Analysis {
	store := NewStore()
	if err := store.Open(); err != nil {
		panic(err)
	}
	defer store.Close()
	store.TtimeoutAnalysis()
	store.TdeadlockAnalysis()
	a := newAnalysis(store)
	store.DblockAnalysis(a.dblock)
	return a
}

func newAnalysis(store *Store) *Analysis {
	return &Analysis{
		dblock:  NewNode(&agg.TransactionCounter{}),
		call:    NewNode(&agg.CallCounter{}),
		dbQuery: NewNode(&agg.DurationCounter{}),
		excp:    NewNode(&agg.Counter{}),

		normalizer: NewQueryNormalizer(),

		store: store,

		callUsrEvent:    make(map[ThreadSessionKey]*EventLog),
		excpUsrEvent:    make(map[ThreadSessionKey]*EventLog),
		dblockUserEvent: make(map[ThreadSessionKey]*dblockState),
	}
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
	return a.dblock
}

func (a *Analysis) Call() *Node {
	return a.call
}

func (a *Analysis) DbQuery() *Node {
	return a.dbQuery
}

func (a *Analysis) Excp() *Node {
	return a.excp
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
	case techlog.EXCP:
		a.store.SaveEvent(event)
		a.handleException(key, event)
	case techlog.CALL:
		a.handleCall(key, event)
	case techlog.CONTEXT:
		a.handleContext(key, event)
	case techlog.TDEADLOCK, techlog.TTIMEOUT, techlog.TLOCK, techlog.SDBL:
		a.store.SaveEvent(event)
	case techlog.DBMSSQL, techlog.DBPOSTGRS:
		a.store.SaveEvent(event)
		a.handleDbQuery(key, event)
	}
}

func (a *Analysis) handleException(key ThreadSessionKey, event *EventLog) {
	exception := event.Value(techlog.EXCEPTION)
	descr := event.Descr()

	if ContainsAny(descr,
		"Выполнение оператора KILL не привело к ошибке СУБД",
		"Сеанс работы завершен администратором",
		"Сеанс отсутствует или удален",
	) {
		return
	}

	ib := event.Value(techlog.P_PROCESS_NAME)
	user := event.Value(techlog.USR)
	context := event.Context()

	if context != "" {
		a.insertException(ib, descr, context)
	} else if user != "" {
		a.excpUsrEvent[key] = event
	}

	if exception == techlog.DATABASE_EXCEPTION &&
		ContainsAny(descr, techlog.DB_LOCK_MSSQL, techlog.DB_LOCK_POSTGRS) {
		// a.dblockUserEvent[key] = &dblockState{
		// 	excp: event,
		// 	db:   &EventLog{},
		// 	call: &EventLog{},
		// }
	}
}

func (a *Analysis) handleCall(key ThreadSessionKey, event *EventLog) {
	user := event.Value(techlog.USR)
	callContext := event.CallContext()

	if callContext != "" {
		ib := event.Value(techlog.P_PROCESS_NAME)
		a.insertCall(ib, callContext, event)
	} else if user != "" {
		a.callUsrEvent[key] = event
	}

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

func (a *Analysis) handleContext(key ThreadSessionKey, event *EventLog) {
	a.handleCallContext(key, event)
	a.handleExceptionContext(key, event)
	a.handleDblockContext(key, event)
}

func (a *Analysis) handleCallContext(key ThreadSessionKey, event *EventLog) {
	eventCall, ok := a.callUsrEvent[key]
	if !ok {
		return
	}

	context := event.Context()
	if context != "" {
		ib := eventCall.Value(techlog.P_PROCESS_NAME)
		a.insertCall(ib, context, eventCall)
	}
	delete(a.callUsrEvent, key)
}

func (a *Analysis) handleExceptionContext(key ThreadSessionKey, event *EventLog) {
	eventExcp, ok := a.excpUsrEvent[key]
	if !ok {
		return
	}

	context := event.Context()
	if context != "" {
		ib := eventExcp.Value(techlog.P_PROCESS_NAME)
		descr := eventExcp.Descr()
		a.insertException(ib, descr, context)
	}
	delete(a.excpUsrEvent, key)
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

func (a *Analysis) handleDbQuery(key ThreadSessionKey, event *EventLog) {
	if event.Duration() < 100000 {
		return
	}

	context := event.Context()
	if context != "" {
		sql := event.Value(techlog.SQL)
		if sql != "" {
			ib := event.Value(techlog.P_PROCESS_NAME)
			digest := a.normalizer.Digest(sql, event.Name())
			duration := event.Duration()
			rows := max(event.Int64Or(techlog.ROWS, 0), 0) + max(event.Int64Or(techlog.ROWS_AFFECTED, 0), 0)

			a.dbQuery.Insert(
				[]string{ib, digest, context},
				agg.UpdateContext{
					Count:    1,
					Duration: duration,
					Rows:     rows,
				},
			)
		}
	}

	if state, ok := a.dblockUserEvent[key]; ok {
		state.db = event
	}
}

func (a *Analysis) insertException(ib, descr, context string) {
	a.excp.Insert([]string{ib, descr, context}, agg.UpdateContext{Count: 1})
}

func (a *Analysis) insertCall(ib, context string, src *EventLog) {
	duration := src.Duration()
	memoryPeak := src.Int64Or(techlog.MEMORY_PEAK, 0)
	cpuTime := src.Int64Or(techlog.CPU_TIME, 0)

	a.call.Insert(
		[]string{ib, context},
		agg.UpdateContext{
			Count:      1,
			Duration:   duration,
			MemoryPeak: memoryPeak,
			CpuTime:    cpuTime,
		},
	)
}

func (a *Analysis) insertDblock(ib, retExcp, digest, context string) {
	a.dblock.Insert([]string{ib, retExcp, digest, context}, agg.UpdateContext{Count: 1})
}

func (a *Analysis) finalize() {
	a.call.Calculate()
	a.dbQuery.Calculate()
	writeHeapProfileBeforeClose()
	a.store.Close()
	a.store.Open()
	a.store.TtimeoutAnalysis()
	a.store.TdeadlockAnalysis()
	a.store.DblockAnalysis(a.dblock)
	a.store.Close()
	if a.keepDB {
		return
	}
	if err := a.store.RemoveFile(); err != nil {
		defLog.Errf("%v", err)
	}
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
