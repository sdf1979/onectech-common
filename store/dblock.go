package store

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/sdf1979/onectech-common/techlog"
)

type dblock struct {
	ID          int64
	EventTime   int64
	ProcessName string
	OSThread    int64
	ConnectID   int64
	DBPID       int64
	HashContext int64
	Descr       string
}

type dblockQuery struct {
	ID          int64
	EventTime   int64
	Duration    sql.NullInt64
	ProcessName string
	OSThread    sql.NullInt64
	ConnectID   sql.NullInt64
	HashQuery   sql.NullInt64
	HashContext sql.NullInt64
	QueryText   sql.NullString
	QueryDigest sql.NullString
	Context     sql.NullString
}

type blockedProcessReport struct {
	ID               int64
	EventTime        int64
	BlockingSPID     sql.NullInt64
	BlockedWaitMS    sql.NullInt64
	ObjectName       sql.NullString
	WaitResource     sql.NullString
	LockMode         sql.NullString
	BlockedLockMode  sql.NullString
	BlockingInputBuf sql.NullString
}

// NoBlockingSource обозначает недоступные данные об источнике блокировки.
const NoBlockingSource = "Нет данных"

func (s *Store) DblockAnalysis(add func([]string, sql.NullInt64)) error {
	var hasBlockedProcessReport bool
	var hasBlockingInputBuf bool
	err := s.db.QueryRow(`
		SELECT EXISTS (
			SELECT 1 FROM main.sqlite_schema
			WHERE type = 'table' AND name = 'blocked_process_report' COLLATE NOCASE
		), EXISTS (
			SELECT 1 FROM pragma_table_info('blocked_process_report')
			WHERE name = 'blocking_inputbuf' COLLATE NOCASE
		)
	`).Scan(&hasBlockedProcessReport, &hasBlockingInputBuf)
	if err != nil {
		return fmt.Errorf("check blocked_process_report table: %w", err)
	}

	dblocks, err := s.databaseLockEvents("dblock")
	if err != nil {
		slog.Error("Ошибка чтения dblock", "error", err)
		return err
	}

	for _, db := range dblocks {
		query, err := s.nextQuery(db)
		if errors.Is(err, sql.ErrNoRows) {
			slog.Warn("Не найден следующий запрос в queries", "dblock_id", db.ID, "dbpid", db.DBPID)
			continue
		}
		if err != nil {
			slog.Error("Ошибка поиска запроса в queries", "dblock_id", db.ID, "error", err)
			return fmt.Errorf("find next query for dblock %d: %w", db.ID, err)
		}
		query.warnMissingText(db.ID)

		if !hasBlockedProcessReport {
			if add != nil {
				add([]string{
					db.ProcessName,
					query.QueryDigest.String,
					query.Context.String,
					NoBlockingSource,
					NoBlockingSource,
				}, sql.NullInt64{})
			}
			continue
		}

		var queryType string
		switch {
		case strings.Contains(db.Descr, techlog.DB_LOCK_MSSQL):
			queryType = techlog.DBMSSQL
		case strings.Contains(db.Descr, techlog.DB_LOCK_POSTGRS):
			queryType = techlog.DBPOSTGRS
		}

		report, err := s.blockedProcessReport(db, hasBlockingInputBuf)
		if errors.Is(err, sql.ErrNoRows) {
			slog.Warn("Не найден предшествующий blocked_process_report", "dblock_id", db.ID, "dbpid", db.DBPID)
			continue
		}
		if err != nil {
			slog.Error("Ошибка поиска blocked_process_report", "dblock_id", db.ID, "error", err)
			return fmt.Errorf("find blocked process report for dblock %d: %w", db.ID, err)
		}
		blockingQuery, duration, err := s.findBlockingQuery(db, query, report)
		if err != nil {
			return err
		}
		source := blockingQuery.QueryDigest.String
		sourceContext := blockingQuery.Context.String
		if source == "" {
			sourceContext = NoBlockingSource
			input := strings.TrimSpace(report.BlockingInputBuf.String)
			if input != "" && queryType != "" {
				source = s.normalizeQuery(input, queryType)
			}
			if source == "" {
				source = NoBlockingSource
			}
		}
		if add != nil {
			add([]string{
				db.ProcessName,
				query.QueryDigest.String,
				query.Context.String,
				source,
				sourceContext,
			}, duration)
		}
	}
	return nil
}

func (s *Store) findBlockingQuery(db dblock, query dblockQuery, report blockedProcessReport) (dblockQuery, sql.NullInt64, error) {
	if !report.BlockingSPID.Valid {
		slog.Warn("Отсутствует blocking_spid", "dblock_id", db.ID, "report_id", report.ID)
		return dblockQuery{}, sql.NullInt64{}, nil
	}

	blockingQueryTmp, err := s.blockingQueryTmp(db.ProcessName, report)
	if errors.Is(err, sql.ErrNoRows) {
		slog.Warn("Не найден запрос блокирующего сеанса", "dblock_id", db.ID, "report_id", report.ID, "blocking_spid", report.BlockingSPID.Int64)
		return dblockQuery{}, sql.NullInt64{}, nil
	}
	if err != nil {
		slog.Error("Ошибка поиска запроса блокирующего сеанса", "dblock_id", db.ID, "report_id", report.ID, "error", err)
		return dblockQuery{}, sql.NullInt64{}, fmt.Errorf("find blocking query for report %d: %w", report.ID, err)
	}
	blockingQueryTmp.warnMissingText(db.ID)
	if !blockingQueryTmp.OSThread.Valid || !blockingQueryTmp.ConnectID.Valid {
		slog.Warn("У запроса блокирующего сеанса отсутствует os_thread или t_connectionid",
			"dblock_id", db.ID, "query_id", blockingQueryTmp.ID)
		return dblockQuery{}, sql.NullInt64{}, nil
	}

	startTran, err := s.transactionStartBefore(
		blockingQueryTmp.ProcessName,
		blockingQueryTmp.OSThread.Int64,
		blockingQueryTmp.ConnectID.Int64,
		blockingQueryTmp.EventTime,
	)
	if errors.Is(err, sql.ErrNoRows) {
		slog.Warn("Не найдено начало транзакции блокирующего сеанса в sdbl",
			"dblock_id", db.ID, "query_id", blockingQueryTmp.ID)
		return dblockQuery{}, sql.NullInt64{}, nil
	}
	if err != nil {
		slog.Error("Ошибка поиска начала транзакции в sdbl", "dblock_id", db.ID, "query_id", blockingQueryTmp.ID, "error", err)
		return dblockQuery{}, sql.NullInt64{}, fmt.Errorf("find transaction start for query %d: %w", blockingQueryTmp.ID, err)
	}
	transactionDuration, err := s.transactionDuration(startTran)
	if err != nil {
		slog.Error("Ошибка поиска окончания транзакции в sdbl", "dblock_id", db.ID, "start_tran_id", startTran.ID, "error", err)
		return dblockQuery{}, sql.NullInt64{}, fmt.Errorf("find transaction end for sdbl %d: %w", startTran.ID, err)
	}
	if !transactionDuration.Valid {
		slog.Warn("Не найдено окончание транзакции блокирующего сеанса в sdbl",
			"dblock_id", db.ID, "start_tran_id", startTran.ID)
	}

	if !query.Duration.Valid {
		slog.Warn("Отсутствует длительность заблокированного запроса", "dblock_id", db.ID, "query_id", query.ID)
		return dblockQuery{}, transactionDuration, nil
	}
	if report.ObjectName.String == "" {
		slog.Warn("Отсутствует object_name", "dblock_id", db.ID, "report_id", report.ID)
		return dblockQuery{}, transactionDuration, nil
	}

	blockingQuery, err := s.blockingQuery(startTran, query.EventTime-query.Duration.Int64, report)
	if errors.Is(err, sql.ErrNoRows) {
		slog.Warn("Не найден запрос блокирующего сеанса по объекту",
			"dblock_id", db.ID, "report_id", report.ID, "object_name", report.ObjectName.String)
		return dblockQuery{}, transactionDuration, nil
	}
	if err != nil {
		slog.Error("Ошибка поиска запроса по объекту", "dblock_id", db.ID, "report_id", report.ID, "error", err)
		return dblockQuery{}, transactionDuration, fmt.Errorf("find blocking query for report %d: %w", report.ID, err)
	}
	blockingQuery.warnMissingText(db.ID)
	return blockingQuery, transactionDuration, nil
}

func (s *Store) transactionDuration(startTran sdbl) (sql.NullInt64, error) {
	if startTran.Func != techlog.BEGIN_TRANSACTION {
		return sql.NullInt64{}, nil
	}
	endTran, err := s.transactionEnd(startTran)
	if errors.Is(err, sql.ErrNoRows) {
		return sql.NullInt64{}, nil
	}
	if err != nil {
		return sql.NullInt64{}, err
	}
	duration := endTran.EventTime - startTran.EventTime
	slog.Debug("Транзакция блокирующего сеанса", "start_tran_id", startTran.ID,
		"end_tran_id", endTran.ID, "func", endTran.Func, "duration_us", duration)
	return sql.NullInt64{Int64: duration, Valid: true}, nil
}

func (s *Store) transactionEnd(startTran sdbl) (sdbl, error) {
	var endTran sdbl
	err := s.db.QueryRow(`
		SELECT id, event_time, p_process_name, os_thread, t_connectid, func, hash_context
		FROM sdbl
		WHERE t_connectid = ? AND os_thread = ? AND p_process_name = ?
		  AND (event_time, id) > (?, ?)
		ORDER BY event_time, id
		LIMIT 1
	`, startTran.ConnectID, startTran.OSThread, startTran.ProcessName, startTran.EventTime, startTran.ID).Scan(
		&endTran.ID,
		&endTran.EventTime,
		&endTran.ProcessName,
		&endTran.OSThread,
		&endTran.ConnectID,
		&endTran.Func,
		&endTran.HashContext,
	)
	if err != nil {
		return sdbl{}, err
	}
	// Следующий BeginTransaction означает, что окончание текущей транзакции пропущено.
	if endTran.Func != techlog.COMMIT_TRANSACTION && endTran.Func != techlog.ROLLBACK_TRANSACTION {
		return sdbl{}, sql.ErrNoRows
	}
	return endTran, nil
}

// databaseLockEvents читает события из таблиц dblock и dbdeadlock с одинаковой схемой.
func (s *Store) databaseLockEvents(table string) ([]dblock, error) {
	rows, err := s.db.Query(`
		SELECT id, event_time, p_process_name, os_thread, t_connectid, dbpid, hash_context, descr
		FROM ` + table + `
		ORDER BY event_time, id
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []dblock
	for rows.Next() {
		var db dblock
		err := rows.Scan(
			&db.ID,
			&db.EventTime,
			&db.ProcessName,
			&db.OSThread,
			&db.ConnectID,
			&db.DBPID,
			&db.HashContext,
			&db.Descr,
		)
		if err != nil {
			return nil, err
		}
		events = append(events, db)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

const dblockQuerySelect = `
		SELECT q.id, q.event_time, q.duration, q.p_process_name, q.os_thread, q.t_connectionid,
		       q.hash_query, q.hash_context,
		       h.data AS query_text, h.digest, c.data AS context
		FROM queries AS q
		LEFT JOIN hash_queries AS h ON h.hash = q.hash_query
		LEFT JOIN strings AS c ON c.hash = q.hash_context
`

func (s *Store) nextQuery(db dblock) (dblockQuery, error) {
	row := s.db.QueryRow(dblockQuerySelect+`
		WHERE q.p_process_name = ? AND q.os_thread = ? AND q.t_connectionid = ?
		  AND q.dbpid = ? AND q.event_time > ?
		ORDER BY q.event_time, q.id
		LIMIT 1
	`, db.ProcessName, db.OSThread, db.ConnectID, db.DBPID, db.EventTime)
	return scanDblockQuery(row)
}

func (s *Store) blockingQueryTmp(processName string, report blockedProcessReport) (dblockQuery, error) {
	row := s.db.QueryRow(dblockQuerySelect+`
		WHERE q.p_process_name = ? AND q.dbpid = ? AND q.event_time <= ?
		ORDER BY q.event_time DESC, q.id DESC
		LIMIT 1
	`, processName, report.BlockingSPID.Int64, report.EventTime)
	return scanDblockQuery(row)
}

var (
	exclusiveLockSQL = regexp.MustCompile(`(?i)\b(XLOCK|TABLOCKX)\b|^\s*(UPDATE|INSERT|DELETE|MERGE)\b`)
	updateLockSQL    = regexp.MustCompile(`(?i)\bUPDLOCK\b|^\s*UPDATE\b`)
)

func (s *Store) blockingQuery(startTran sdbl, endTime int64, report blockedProcessReport) (dblockQuery, error) {
	objectName := report.ObjectName.String
	rows, err := s.db.Query(dblockQuerySelect+`
		WHERE q.p_process_name = ? AND q.os_thread = ? AND q.t_connectionid = ?
		  AND q.dbpid = ? AND q.event_time BETWEEN ? AND ?
		  AND instr(lower(h.data), lower(?)) > 0
		ORDER BY q.event_time DESC, q.id DESC
	`, startTran.ProcessName, startTran.OSThread, startTran.ConnectID,
		report.BlockingSPID.Int64, startTran.EventTime, endTime, objectName)
	if err != nil {
		return dblockQuery{}, err
	}
	defer rows.Close()

	// Match the complete identifier, including names quoted with brackets.
	object := regexp.MustCompile(`(?i)(^|[^\pL\pN_@$#])` + regexp.QuoteMeta(objectName) + `($|[^\pL\pN_@$#])`)
	var preferred *regexp.Regexp
	switch strings.ToUpper(report.LockMode.String) {
	case "X":
		preferred = exclusiveLockSQL
	case "U":
		preferred = updateLockSQL
	}

	var latest dblockQuery
	var found bool
	for rows.Next() {
		candidate, err := scanDblockQuery(rows)
		if err != nil {
			return dblockQuery{}, err
		}
		if !object.MatchString(candidate.QueryText.String) {
			continue
		}
		if preferred == nil || preferred.MatchString(candidate.QueryText.String) {
			return candidate, nil
		}
		if !found {
			latest = candidate
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		return dblockQuery{}, err
	}
	if !found {
		return dblockQuery{}, sql.ErrNoRows
	}
	return latest, nil
}

func scanDblockQuery(row interface{ Scan(...any) error }) (dblockQuery, error) {
	var query dblockQuery
	err := row.Scan(
		&query.ID,
		&query.EventTime,
		&query.Duration,
		&query.ProcessName,
		&query.OSThread,
		&query.ConnectID,
		&query.HashQuery,
		&query.HashContext,
		&query.QueryText,
		&query.QueryDigest,
		&query.Context,
	)
	return query, err
}

func (q dblockQuery) warnMissingText(dblockID int64) {
	if q.QueryText.String == "" {
		slog.Warn("Отсутствует текст запроса в hash_queries", "dblock_id", dblockID, "query_id", q.ID)
	}
	if q.Context.String == "" {
		slog.Warn("Отсутствует текст контекста в strings", "dblock_id", dblockID, "query_id", q.ID)
	}
}

func (s *Store) blockedProcessReport(db dblock, hasBlockingInputBuf bool) (blockedProcessReport, error) {
	var report blockedProcessReport
	inputBuf := "NULL"
	if hasBlockingInputBuf {
		inputBuf = "blocking_inputbuf"
	}
	err := s.db.QueryRow(`
		SELECT id, event_time, blocking_spid, blocked_waittime_ms,
		       object_name, blocked_waitresource, lock_mode, blocked_lock_mode, `+inputBuf+`
		FROM blocked_process_report
		WHERE database_name = ? AND blocked_spid = ? AND event_time < ?
		ORDER BY event_time DESC, id DESC
		LIMIT 1
	`, db.ProcessName, db.DBPID, db.EventTime).Scan(
		&report.ID,
		&report.EventTime,
		&report.BlockingSPID,
		&report.BlockedWaitMS,
		&report.ObjectName,
		&report.WaitResource,
		&report.LockMode,
		&report.BlockedLockMode,
		&report.BlockingInputBuf,
	)
	if err != nil {
		return report, err
	}

	objectName := strings.TrimSpace(report.ObjectName.String)
	if len(objectName) >= 4 && strings.EqualFold(objectName[:4], "dbo.") {
		objectName = objectName[4:]
	}
	report.ObjectName.String = objectName
	return report, nil
}
