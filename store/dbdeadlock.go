package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/sdf1979/onectech-common/techlog"
)

// DbdeadlockAnalysis группирует взаимоблокировки СУБД по запросам и контекстам участников.
func (s *Store) DbdeadlockAnalysis(add func([]string, sql.NullInt64)) error {
	events, err := s.databaseLockEvents("dbdeadlock")
	if err != nil {
		return fmt.Errorf("read dbdeadlock: %w", err)
	}
	if len(events) == 0 {
		return nil
	}

	var hasDeadlockReport bool
	err = s.db.QueryRow(`
		SELECT EXISTS (
			SELECT 1 FROM main.sqlite_schema
			WHERE type = 'table' AND name = 'xml_deadlock_report' COLLATE NOCASE
		)
	`).Scan(&hasDeadlockReport)
	if err != nil {
		return fmt.Errorf("check xml_deadlock_report table: %w", err)
	}

	for _, event := range events {
		query, err := s.nextQuery(event)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("find victim query for dbdeadlock %d: %w", event.ID, err)
		}

		// EXCP возникает до завершения запроса. Следующий запрос того же
		// соединения мог начаться уже после взаимоблокировки.
		digest, context := NoBlockingSource, ""
		var victimStart sql.NullInt64
		if err == nil && query.Duration.Valid && query.EventTime-query.Duration.Int64 <= event.EventTime {
			victimStart = sql.NullInt64{Int64: query.EventTime - query.Duration.Int64, Valid: true}
			if query.QueryDigest.String != "" {
				digest = query.QueryDigest.String
			}
			context = query.Context.String
		}
		if context == "" {
			context, err = s.digest(event.HashContext)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("read context for dbdeadlock %d: %w", event.ID, err)
			}
		}
		if context == "" {
			context = NoBlockingSource
		}

		source, sourceContext := NoBlockingSource, NoBlockingSource
		var modes string
		var duration sql.NullInt64
		if hasDeadlockReport && strings.Contains(event.Descr, techlog.DB_DEADLOCK_MSSQL) {
			owner, err := s.deadlockOwner(event, victimStart)
			if err != nil {
				return fmt.Errorf("find owner for dbdeadlock %d: %w", event.ID, err)
			}
			modes = owner.modes
			if owner.QueryDigest.String != "" {
				source = owner.QueryDigest.String
			}
			if owner.Context.String != "" {
				sourceContext = owner.Context.String
			}
			if owner.OSThread.Valid && owner.ConnectID.Valid {
				duration, err = s.deadlockTransactionDuration(owner.dblockQuery)
				if err != nil {
					return fmt.Errorf("find owner transaction for dbdeadlock %d: %w", event.ID, err)
				}
			}
		}
		if add != nil {
			add([]string{event.ProcessName, digest, context, source, sourceContext, modes}, duration)
		}
	}
	return nil
}

type deadlockParticipant struct {
	dblockQuery
	// Для каждой связи порядок режимов фиксирован: жертва, источник.
	modes string
}

// deadlockOwner ищет запрос владельца и обе связи участников в одном графе.
func (s *Store) deadlockOwner(event dblock, victimStart sql.NullInt64) (deadlockParticipant, error) {
	// DISTINCT объединяет повторные связи одной пары по разным ресурсам.
	// Двух строк достаточно, чтобы обнаружить неоднозначность на ближайшее время.
	var graphTime int64
	var matches, reverseMatches int
	var spid, queryHash sql.NullInt64
	var database, victimMode, ownerMode, reverseVictimMode, reverseOwnerMode sql.NullString
	err := s.db.QueryRow(`
		WITH candidates AS (
			SELECT DISTINCT event_time, deadlock_id, waiter_process_id, owner_process_id,
			       owner_spid, owner_database_name, owner_hash_query, waiter_lock_mode, owner_lock_mode
			FROM xml_deadlock_report
			WHERE row_kind = 'edge' AND waiter_is_victim = 1 AND waiter_spid = ?
			  AND waiter_database_name = ? COLLATE NOCASE AND event_time <= ?
			ORDER BY event_time DESC
			LIMIT 2
		), nearest AS (
			SELECT *, count(*) OVER (PARTITION BY event_time) AS matches
			FROM candidates
			ORDER BY event_time DESC
			LIMIT 1
		), reverse_edges AS (
			SELECT DISTINCT r.owner_lock_mode, r.waiter_lock_mode, 1 AS present
			FROM nearest AS n
			JOIN xml_deadlock_report AS r ON r.deadlock_id = n.deadlock_id
			  AND r.waiter_process_id = n.owner_process_id
			  AND r.owner_process_id = n.waiter_process_id
			WHERE r.row_kind = 'edge'
		)
		SELECT n.event_time, n.owner_spid, n.owner_database_name, n.owner_hash_query, n.matches,
		       n.waiter_lock_mode, n.owner_lock_mode, r.owner_lock_mode, r.waiter_lock_mode,
		       count(r.present) OVER ()
		FROM nearest AS n
		LEFT JOIN reverse_edges AS r ON 1 = 1
		LIMIT 1
	`, event.DBPID, event.ProcessName, event.EventTime).Scan(
		&graphTime, &spid, &database, &queryHash, &matches,
		&victimMode, &ownerMode, &reverseVictimMode, &reverseOwnerMode, &reverseMatches,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return deadlockParticipant{}, nil
	}
	if err != nil {
		return deadlockParticipant{}, err
	}
	if matches != 1 || !spid.Valid || spid.Int64 == event.DBPID {
		return deadlockParticipant{}, nil
	}
	// SPID может использоваться повторно. Граф не должен предшествовать запросу жертвы.
	if victimStart.Valid && graphTime < victimStart.Int64 {
		return deadlockParticipant{}, nil
	}

	modes := []string{victimMode.String, ownerMode.String}
	if reverseMatches == 1 {
		modes = append(modes, reverseVictimMode.String, reverseOwnerMode.String)
	}
	owner := deadlockParticipant{modes: strings.Join(modes, techlog.DeadlockPairSeparator)}
	if database.String == "" {
		return owner, nil
	}

	queries, err := s.db.Query(dblockQuerySelect+`
		WHERE q.p_process_name = ? COLLATE NOCASE AND q.dbpid = ?
		  AND q.event_time >= ? AND q.event_time - q.duration <= ?
		  AND (? IS NULL OR q.hash_query = ?)
		ORDER BY q.event_time, q.id
		LIMIT 2
	`, database.String, spid.Int64, graphTime, graphTime, queryHash, queryHash)
	if err != nil {
		return deadlockParticipant{}, err
	}
	defer queries.Close()
	if !queries.Next() {
		return owner, queries.Err()
	}
	query, err := scanDblockQuery(queries)
	if err != nil {
		return deadlockParticipant{}, err
	}
	if !queries.Next() {
		owner.dblockQuery = query
	}
	return owner, queries.Err()
}

func (s *Store) deadlockTransactionDuration(owner dblockQuery) (sql.NullInt64, error) {
	start, err := s.transactionStartBefore(owner.ProcessName, owner.OSThread.Int64,
		owner.ConnectID.Int64, owner.EventTime)
	if errors.Is(err, sql.ErrNoRows) {
		return sql.NullInt64{}, nil
	}
	if err != nil {
		return sql.NullInt64{}, err
	}
	duration, err := s.transactionDuration(start)
	if duration.Valid && start.EventTime+duration.Int64 < owner.EventTime {
		return sql.NullInt64{}, nil
	}
	return duration, err
}

func (s *Store) saveDbdeadlock(event Event, descr string) error {
	return s.saveDatabaseLockEvent(event, descr, `INSERT INTO dbdeadlock
		(event_time, p_process_name, os_thread, t_connectid, dbpid, hash_context, descr)
		VALUES (?, ?, ?, ?, ?, ?, ?)`)
}
