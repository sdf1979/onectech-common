package store

import (
	"database/sql"
	"strconv"
	"strings"
	"time"

	"github.com/sdf1979/onectech-common/techlog"
)

// Event provides the log fields used when recording an event in SQLite.
type Event interface {
	Name() string
	Time() time.Time
	Duration() int64
	Value(key string) string
}

func (s *Store) SaveEvent(event Event, logError func(string, ...any)) {
	if s.countSave >= s.batchSize {
		if err := s.commitTran(logError); err != nil {
			logError("Error commit transaction: %v", err)
		}
		if err := s.openTran(); err != nil {
			logError("Error open transaction: %v", err)
		}
		s.countSave = 0
	}

	switch event.Name() {
	case techlog.CALL:
		if err := s.saveCall(event); err != nil {
			logError("Error saving CALL event: %v", err)
			return
		}
		s.countSave++
	case techlog.CONTEXT, "CONTEXT":
		if err := s.saveContext(event); err != nil {
			logError("Error saving CONTEXT event: %v", err)
			return
		}
		s.countSave++
	case techlog.EXCP:
		if err := s.saveException(event); err != nil {
			logError("Error saving EXCP event: %v", err)
		} else {
			s.countSave++
		}
		if event.Value(techlog.EXCEPTION) != techlog.DATABASE_EXCEPTION {
			return
		}
		descr := event.Value(techlog.DESCR)
		switch {
		case strings.Contains(descr, techlog.DB_DEADLOCK_MSSQL), strings.Contains(descr, techlog.DB_DEADLOCK_POSTGRES):
			if err := s.saveDbdeadlock(event, descr); err != nil {
				logError("Error saving dbdeadlock event: %v", err)
				return
			}
		case strings.Contains(descr, techlog.DB_LOCK_MSSQL), strings.Contains(descr, techlog.DB_LOCK_POSTGRS):
			if err := s.saveDblock(event, descr); err != nil {
				logError("Error saving dblock event: %v", err)
				return
			}
		default:
			return
		}
		s.countSave++
	case techlog.TLOCK:
		if event.Value(techlog.ALREADY_LOCKED) == techlog.TRUE {
			return
		}
		s.saveTlock(event)
		s.countSave++
	case techlog.TTIMEOUT:
		s.saveTtimeout(event)
		s.countSave++
	case techlog.TDEADLOCK:
		s.saveTdeadlock(event)
		s.countSave++
	case techlog.SDBL:
		funcName := event.Value(techlog.FUNC)
		if funcName != techlog.BEGIN_TRANSACTION && funcName != techlog.COMMIT_TRANSACTION && funcName != techlog.ROLLBACK_TRANSACTION {
			return
		}
		if err := s.saveSdbl(event, funcName); err != nil {
			logError("Error saving SDBL event with Func=%s: %v", funcName, err)
			return
		}
		s.countSave++
	case techlog.DBMSSQL, techlog.DBPOSTGRS:
		if event.Value(techlog.CONTEXT) == "" {
			return
		}
		if err := s.saveQuery(event); err != nil {
			logError("Error saving %s event: %v", event.Name(), err)
			return
		}
		s.countSave++
	}
}

func (s *Store) closeStmt(stmt *sql.Stmt, logError func(string, ...any)) {
	if stmt != nil {
		if err := stmt.Close(); err != nil {
			logError("%v", err)
		}
	}
}

func (s *Store) openTran() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	s.tx = tx

	queryContext := `INSERT INTO strings (hash, data) VALUES (?, ?)`
	stmtInsertContext, err := s.tx.Prepare(queryContext)
	if err != nil {
		return err
	}
	s.stmtInsertString = stmtInsertContext

	s.stmtInsertCall, err = tx.Prepare(`INSERT INTO calls
		(id, event_time, os_thread, t_connectid, session_id, p_process_name,
		 hash_context, hash_method, duration, cpu_time, memory_peak)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	s.stmtInsertContext, err = tx.Prepare(`INSERT INTO contexts
		(id, event_time, os_thread, t_connectid, session_id, hash_context)
		VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}

	s.stmtInsertException, err = tx.Prepare(`INSERT INTO exceptions
		(id, event_time, os_thread, t_connectid, session_id, p_process_name, exception, level, usr,
		 hash_context, descr, descr_normalized)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}

	queryHash := `INSERT INTO hash_queries (hash, data, digest) VALUES (?, ?, ?)`
	stmtInsertQueryHash, err := s.tx.Prepare(queryHash)
	if err != nil {
		return err
	}
	s.stmtInsertQueryHash = stmtInsertQueryHash

	queryEvent := `INSERT INTO queries
		(event_time, duration, p_process_name, os_thread, t_connectionid, hash_query, hash_context, dbpid, rows_count)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
	stmtInsertQuery, err := s.tx.Prepare(queryEvent)
	if err != nil {
		return err
	}
	s.stmtInsertQuery = stmtInsertQuery

	queryTtimeout := `INSERT INTO ttimeout (event_time, p_process_name, os_thread, t_connectid, wait_connections, hash_context) VALUES (?, ?, ?, ?, ?, ?)`
	stmtInserTtimeout, err := s.tx.Prepare(queryTtimeout)
	if err != nil {
		return err
	}
	s.stmtInsertTtimeout = stmtInserTtimeout

	queryTdeadlock := `INSERT INTO tdeadlock
		(event_time, p_process_name, os_thread, t_connectid, deadlock_connection_intersections, hash_context)
		VALUES (?, ?, ?, ?, ?, ?)`
	stmtInsertTdeadlock, err := s.tx.Prepare(queryTdeadlock)
	if err != nil {
		return err
	}
	s.stmtInsertTdeadlock = stmtInsertTdeadlock

	queryTlock := `INSERT INTO tlock (event_time, duration, p_process_name, os_thread, t_connectid, regions, locks, wait_connections, hash_context) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
	stmtInsertTlock, err := s.tx.Prepare(queryTlock)
	if err != nil {
		return err
	}
	s.stmtInsertTlock = stmtInsertTlock

	querySdbl := `INSERT INTO sdbl (event_time, p_process_name, os_thread, t_connectid, func, hash_context) VALUES (?, ?, ?, ?, ?, ?)`
	stmtInsertSdbl, err := s.tx.Prepare(querySdbl)
	if err != nil {
		return err
	}
	s.stmtInsertSdbl = stmtInsertSdbl

	return nil
}

func (s *Store) commitTran(logError func(string, ...any)) error {
	s.closeStmt(s.stmtInsertString, logError)
	s.closeStmt(s.stmtInsertCall, logError)
	s.closeStmt(s.stmtInsertContext, logError)
	s.closeStmt(s.stmtInsertException, logError)
	s.closeStmt(s.stmtInsertQueryHash, logError)
	s.closeStmt(s.stmtInsertQuery, logError)
	s.closeStmt(s.stmtInsertTtimeout, logError)
	s.closeStmt(s.stmtInsertTdeadlock, logError)
	s.closeStmt(s.stmtInsertTlock, logError)
	s.closeStmt(s.stmtInsertSdbl, logError)

	if err := s.tx.Commit(); err != nil {
		return err
	}

	return nil
}

func (s *Store) saveTtimeout(event Event) error {
	hash, err := s.hashString(event.Value(techlog.CONTEXT))
	if err != nil {
		return err
	}
	osThread, err := strconv.ParseInt(event.Value(techlog.OS_THREAD), 10, 64)
	if err != nil {
		return err
	}
	tConnectId, err := strconv.ParseInt(event.Value(techlog.T_CONNECT_ID), 10, 64)
	if err != nil {
		return err
	}

	_, err = s.stmtInsertTtimeout.Exec(
		event.Time().UnixMicro(),
		event.Value(techlog.P_PROCESS_NAME),
		osThread,
		tConnectId,
		event.Value(techlog.WAIT_CONNECTION),
		int64(hash))
	return err
}

func (s *Store) saveDblock(event Event, descr string) error {
	return s.saveDatabaseLockEvent(event, descr, `INSERT INTO dblock
		(event_time, p_process_name, os_thread, t_connectid, dbpid, hash_context, descr)
		VALUES (?, ?, ?, ?, ?, ?, ?)`)
}

func (s *Store) saveDatabaseLockEvent(event Event, descr, insertSQL string) error {
	osThread, err := strconv.ParseInt(event.Value(techlog.OS_THREAD), 10, 64)
	if err != nil {
		return err
	}
	tConnectID, err := strconv.ParseInt(event.Value(techlog.T_CONNECT_ID), 10, 64)
	if err != nil {
		return err
	}
	dbPID, err := strconv.ParseInt(event.Value(techlog.DBPID), 10, 64)
	if err != nil {
		return err
	}
	contextHash, err := s.hashString(event.Value(techlog.CONTEXT))
	if err != nil {
		return err
	}

	_, err = s.tx.Exec(insertSQL,
		event.Time().UnixMicro(),
		event.Value(techlog.P_PROCESS_NAME),
		osThread,
		tConnectID,
		dbPID,
		contextHash,
		s.trimQuotedString(descr),
	)
	return err
}

func (s *Store) saveTdeadlock(event Event) error {
	osThread, err := strconv.ParseInt(event.Value(techlog.OS_THREAD), 10, 64)
	if err != nil {
		return err
	}
	tConnectID, err := strconv.ParseInt(event.Value(techlog.T_CONNECT_ID), 10, 64)
	if err != nil {
		return err
	}
	intersectionsHash, err := s.hashString(event.Value(techlog.DEADLOCK_CONNECTION_INTERSECTIONS))
	if err != nil {
		return err
	}
	contextHash, err := s.hashString(event.Value(techlog.CONTEXT))
	if err != nil {
		return err
	}

	_, err = s.stmtInsertTdeadlock.Exec(
		event.Time().UnixMicro(),
		event.Value(techlog.P_PROCESS_NAME),
		osThread,
		tConnectID,
		intersectionsHash,
		contextHash,
	)
	return err
}

func (s *Store) saveTlock(event Event) error {
	hash, err := s.hashString(event.Value(techlog.CONTEXT))
	if err != nil {
		return err
	}
	osThread, err := strconv.ParseInt(event.Value(techlog.OS_THREAD), 10, 64)
	if err != nil {
		return err
	}
	tConnectId, err := strconv.ParseInt(event.Value(techlog.T_CONNECT_ID), 10, 64)
	if err != nil {
		return err
	}

	_, err = s.stmtInsertTlock.Exec(
		event.Time().UnixMicro(),
		event.Duration(),
		event.Value(techlog.P_PROCESS_NAME),
		osThread,
		tConnectId,
		s.trimQuotedString(event.Value(techlog.REGIONS)),
		s.trimQuotedString(event.Value(techlog.LOCKS)),
		event.Value(techlog.WAIT_CONNECTION),
		int64(hash))
	return err
}

func (s *Store) saveSdbl(event Event, funcName string) error {
	hash, err := s.hashString(event.Value(techlog.CONTEXT))
	if err != nil {
		return err
	}
	osThread, err := strconv.ParseInt(event.Value(techlog.OS_THREAD), 10, 64)
	if err != nil {
		return err
	}
	tConnectId, err := strconv.ParseInt(event.Value(techlog.T_CONNECT_ID), 10, 64)
	if err != nil {
		return err
	}

	_, err = s.stmtInsertSdbl.Exec(
		event.Time().UnixMicro(),
		event.Value(techlog.P_PROCESS_NAME),
		osThread,
		tConnectId,
		funcName,
		int64(hash))
	return err
}

func (s *Store) saveQuery(event Event) error {
	queryHash, err := s.hashQuery(event.Value(techlog.SQL), event.Name())
	if err != nil {
		return err
	}
	contextHash, err := s.hashString(event.Value(techlog.CONTEXT))
	if err != nil {
		return err
	}

	osThread, osThreadErr := strconv.ParseInt(event.Value(techlog.OS_THREAD), 10, 64)
	connectionID, connectionIDErr := strconv.ParseInt(event.Value(techlog.T_CONNECT_ID), 10, 64)
	dbPID, dbPIDErr := strconv.ParseInt(event.Value(techlog.DBPID), 10, 64)
	_, err = s.stmtInsertQuery.Exec(
		event.Time().UnixMicro(),
		event.Duration(),
		event.Value(techlog.P_PROCESS_NAME),
		sql.NullInt64{Int64: osThread, Valid: osThreadErr == nil},
		sql.NullInt64{Int64: connectionID, Valid: connectionIDErr == nil},
		queryHash,
		contextHash,
		sql.NullInt64{Int64: dbPID, Valid: dbPIDErr == nil},
		queryRows(event.Value(techlog.ROWS))+queryRows(event.Value(techlog.ROWS_AFFECTED)),
	)
	return err
}

func queryRows(value string) int64 {
	rows, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0
	}
	return max(rows, 0)
}
