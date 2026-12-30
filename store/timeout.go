package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/sdf1979/onectech-common/techlog"
)

type ttimeout struct {
	ID              int64
	EventTime       int64
	ProcessName     string
	OSThread        int64
	ConnectID       int64
	WaitConnections string
	HashContext     int64
}

func (s *Store) TtimeoutAnalysis(add func([]string)) error {
	return s.TtimeoutAnalysisWithDuration(func(path []string, _ sql.NullInt64) {
		add(path)
	})
}

// TtimeoutAnalysisWithDuration передаёт длительность транзакции источника в микросекундах.
func (s *Store) TtimeoutAnalysisWithDuration(add func([]string, sql.NullInt64)) error {
	return s.TtimeoutAnalysisByEvent(func(_ int64, path []string, duration sql.NullInt64) {
		add(path, duration)
	})
}

// TtimeoutAnalysisByEvent передаёт одну запись на каждый TTIMEOUT с его ID.
func (s *Store) TtimeoutAnalysisByEvent(add func(int64, []string, sql.NullInt64)) error {
	ttimeouts, err := s.ttimeouts()
	if err != nil {
		return err
	}

	for _, tt := range ttimeouts {
		if err := s.investigateTtimeout(tt, add); err != nil {
			return fmt.Errorf("analyze TTIMEOUT %d: %w", tt.ID, err)
		}
	}

	return nil
}

func (s *Store) investigateTtimeout(tt ttimeout, add func(int64, []string, sql.NullInt64)) error {
	victim, err := s.victimTlock(tt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	region, contextHash := NoBlockingSource, tt.HashContext
	if err == nil {
		region, contextHash = victim.regionsWithLockTypes(), victim.HashContext
	}
	context, _ := s.digest(contextHash)
	if context == "" {
		context = NoBlockingSource
	}
	var source tlock
	var transaction sdbl
	matched := false
	for connection := range strings.SplitSeq(victim.WaitConnections, ",") {
		victim.WaitConnections = strings.TrimSpace(connection)
		if victim.WaitConnections == "" {
			continue
		}
		start, err := s.sourceTransactionBlocking(victim)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		lock, err := s.sourceTlock(victim, start)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if !matched || lock.EventTime < source.EventTime || (lock.EventTime == source.EventTime && lock.ID < source.ID) {
			source, transaction = lock, start
			matched = true
		}
	}
	if !matched {
		add(tt.ID, []string{tt.ProcessName, region, context, NoBlockingSource, NoBlockingSource}, sql.NullInt64{})
		return nil
	}
	duration, err := s.transactionDuration(transaction)
	if err != nil {
		return err
	}
	sourceContext, _ := s.digest(source.HashContext)
	add(tt.ID, []string{tt.ProcessName, region, context, source.regionsWithLockTypes(), sourceContext}, duration)
	return nil
}

func (s *Store) ttimeouts() ([]ttimeout, error) {
	rows, err := s.db.Query(`
        SELECT id, event_time, p_process_name, os_thread, t_connectid, wait_connections, hash_context
        FROM ttimeout
        ORDER BY event_time
    `)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var timeouts []ttimeout
	for rows.Next() {
		var tt ttimeout
		err := rows.Scan(
			&tt.ID,
			&tt.EventTime,
			&tt.ProcessName,
			&tt.OSThread,
			&tt.ConnectID,
			&tt.WaitConnections,
			&tt.HashContext,
		)
		if err != nil {
			return nil, err
		}
		timeouts = append(timeouts, tt)
	}

	if err = rows.Err(); err != nil {
		return nil, err
	}
	return timeouts, nil
}

func (s *Store) victimTlock(tt ttimeout) (tlock, error) {
	var tl tlock
	row := s.db.QueryRow(`
        SELECT id, event_time, duration, p_process_name, os_thread, t_connectid, regions, locks, wait_connections, hash_context
        FROM tlock
        WHERE os_thread = ? AND t_connectid = ? AND p_process_name = ? AND event_time >= ?
		ORDER BY event_time
        LIMIT 1
    `, tt.OSThread, tt.ConnectID, tt.ProcessName, tt.EventTime)

	err := row.Scan(
		&tl.ID,
		&tl.EventTime,
		&tl.Duration,
		&tl.ProcessName,
		&tl.OSThread,
		&tl.ConnectID,
		&tl.Regions,
		&tl.Locks,
		&tl.WaitConnections,
		&tl.HashContext,
	)
	if err != nil {
		return tl, err
	}
	return tl, nil
}

func (s *Store) sourceTransactionBlocking(tl tlock) (sdbl, error) {
	var sl sdbl
	row := s.db.QueryRow(`
        SELECT id, event_time, p_process_name, os_thread, t_connectid, func, hash_context
        FROM sdbl
        WHERE t_connectid = ? AND p_process_name = ? AND func = ? AND event_time <= ?
		ORDER BY event_time DESC
        LIMIT 1
    `, tl.WaitConnections, tl.ProcessName, techlog.BEGIN_TRANSACTION, tl.EventTime-tl.Duration)

	err := row.Scan(
		&sl.ID,
		&sl.EventTime,
		&sl.ProcessName,
		&sl.OSThread,
		&sl.ConnectID,
		&sl.Func,
		&sl.HashContext,
	)
	if err != nil {
		return sl, err
	}
	return sl, nil
}

// sourceTlock возвращает первую конфликтующую блокировку в транзакции источника.
func (s *Store) sourceTlock(tlVictim tlock, slSource sdbl) (tlock, error) {
	condition, args := s.buildLikeCondition(tlVictim.Regions)

	query := `SELECT id, event_time, duration, p_process_name, os_thread, t_connectid, regions, locks, wait_connections, hash_context
        FROM tlock
        WHERE os_thread = ? AND t_connectid = ? AND p_process_name = ? AND event_time > ? AND event_time <= ?
		` + condition + `
		ORDER BY event_time, id`

	allArgs := []any{
		slSource.OSThread, slSource.ConnectID, slSource.ProcessName, slSource.EventTime, tlVictim.EventTime - tlVictim.Duration,
	}

	allArgs = append(allArgs, args...)

	rows, err := s.db.Query(query, allArgs...)
	if err != nil {
		return tlock{}, err
	}
	defer rows.Close()

	bdVictim := newBlockedData(tlVictim)
	for rows.Next() {
		var tl tlock
		err := rows.Scan(
			&tl.ID,
			&tl.EventTime,
			&tl.Duration,
			&tl.ProcessName,
			&tl.OSThread,
			&tl.ConnectID,
			&tl.Regions,
			&tl.Locks,
			&tl.WaitConnections,
			&tl.HashContext,
		)
		if err != nil {
			return tlock{}, err
		}
		if bdVictim.isBlocked(newBlockedData(tl)) {
			return tl, nil
		}
	}

	if err = rows.Err(); err != nil {
		return tlock{}, err
	}
	return tlock{}, sql.ErrNoRows
}

func (s *Store) buildLikeCondition(region string) (string, []any) {
	prefixes := strings.Split(region, ",")

	placeholders := make([]string, len(prefixes))
	args := make([]any, len(prefixes))
	for i, p := range prefixes {
		placeholders[i] = "regions LIKE ?"
		args[i] = "%" + p + "%"
	}

	condition := "AND (" + strings.Join(placeholders, " OR ") + ")"
	return condition, args
}
