package store

import (
	"database/sql"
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
	ttimeouts, err := s.ttimeouts()
	if err != nil {
		return err
	}

	for _, ttimeoutVictim := range ttimeouts {

		tlVictim, err := s.victimTlock(ttimeoutVictim)
		if err != nil {
			continue
		}

		slSource, err := s.sourceTransactionBlocking(tlVictim)
		if err != nil {
			continue
		}

		tlSource, err := s.sourceTlock(tlVictim, slSource)
		if err != nil {
			continue
		}

		duration, err := s.transactionDuration(slSource)
		if err != nil {
			return fmt.Errorf("find transaction duration for TTIMEOUT %d: %w", ttimeoutVictim.ID, err)
		}
		s.investigateTtimeout(tlVictim, tlSource, duration, add)
	}

	return nil
}

func (s *Store) investigateTtimeout(tlVictim tlock, tlSource []tlock, duration sql.NullInt64, add func([]string, sql.NullInt64)) {

	posComma := strings.Index(tlVictim.WaitConnections, ",")
	if posComma != -1 {
		panic(fmt.Sprintf("WaitConnections=%s", tlVictim.WaitConnections))
	}

	bdVictim := newBlockedData(tlVictim)
	isAllBlocked := 0
	for _, tl := range tlSource {
		bdSource := newBlockedData(tl)
		isBlocked := bdVictim.isBlocked(bdSource)
		if isBlocked {
			contextVictim, _ := s.digest(tlVictim.HashContext)
			contextSource, _ := s.digest(tl.HashContext)
			add([]string{tlVictim.ProcessName, tlVictim.regionsWithLockTypes(), contextVictim, tl.regionsWithLockTypes(), contextSource}, duration)
			isAllBlocked++
		}
	}
	if isAllBlocked == 0 || isAllBlocked > 1 {
		//TODO подумать что делать в случае, если виновник не найден или два виновника
	}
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

func (s *Store) sourceTlock(tlVictim tlock, slSource sdbl) ([]tlock, error) {
	condition, args := s.buildLikeCondition(tlVictim.Regions)

	query := `SELECT id, event_time, duration, p_process_name, os_thread, t_connectid, regions, locks, wait_connections, hash_context
        FROM tlock
        WHERE os_thread = ? AND t_connectid = ? AND p_process_name = ? AND event_time >= ? AND event_time <= ?
		` + condition + `
		ORDER BY event_time desc`

	allArgs := []any{
		slSource.OSThread, slSource.ConnectID, slSource.ProcessName, slSource.EventTime, tlVictim.EventTime - tlVictim.Duration,
	}

	allArgs = append(allArgs, args...)

	rows, err := s.db.Query(query, allArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tlocks []tlock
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
			return nil, err
		}
		tlocks = append(tlocks, tl)
	}

	if err = rows.Err(); err != nil {
		return nil, err
	}
	return tlocks, nil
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
