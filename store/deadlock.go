package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/sdf1979/onectech-common/techlog"
)

type tdeadlock struct {
	ID                      int64
	EventTime               int64
	ProcessName             string
	OSThread                int64
	ConnectID               int64
	ConnectionIntersections string
	Context                 string
}

func (s *Store) TdeadlockAnalysis(add func([]string)) error {
	return s.TdeadlockAnalysisWithDuration(func(path []string, _ sql.NullInt64) {
		add(path)
	})
}

// TdeadlockAnalysisWithDuration передаёт длительность транзакции второго участника в микросекундах.
func (s *Store) TdeadlockAnalysisWithDuration(add func([]string, sql.NullInt64)) error {
	tdeadlocks, err := s.tdeadlocks()
	if err != nil {
		return err
	}

	for _, td := range tdeadlocks {
		victimID := strconv.FormatInt(td.ConnectID, 10)
		var secondID string
		for line := range strings.SplitSeq(td.ConnectionIntersections, "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			if fields[0] == victimID {
				secondID = fields[1]
				break
			}
			if fields[1] == victimID {
				secondID = fields[0]
				break
			}
		}

		secondConnectID, err := strconv.ParseInt(secondID, 10, 64)
		if err != nil || secondConnectID == td.ConnectID {
			continue
		}

		tlVictimSecond, err := s.secondTlock(td, td.ConnectID, secondConnectID, &td.OSThread)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("find victim TLOCK for TDEADLOCK %d: %w", td.ID, err)
		}

		tlSecond, err := s.secondTlock(td, secondConnectID, td.ConnectID, nil)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("find other connection TLOCK for TDEADLOCK %d: %w", td.ID, err)
		}

		startTranVictim, err := s.transactionStart(tlVictimSecond)
		if err != nil {
			return fmt.Errorf("find victim transaction start for TDEADLOCK %d: %w", td.ID, err)
		}

		startTran, err := s.transactionStart(tlSecond)
		if err != nil {
			return fmt.Errorf("find other connection transaction start for TDEADLOCK %d: %w", td.ID, err)
		}

		duration, err := s.transactionDuration(startTran)
		if err != nil {
			return fmt.Errorf("find other connection transaction duration for TDEADLOCK %d: %w", td.ID, err)
		}

		tlVictimFirst, err := s.firstTlock(tlVictimSecond, tlSecond, startTranVictim.EventTime, tlVictimSecond.EventTime)
		if err != nil {
			return fmt.Errorf("find first victim TLOCK for TDEADLOCK %d: %w", td.ID, err)
		}

		tlFirst, err := s.firstTlock(tlSecond, tlVictimSecond, startTran.EventTime, tlSecond.EventTime)
		if err != nil {
			return fmt.Errorf("find first TLOCK of other connection for TDEADLOCK %d: %w", td.ID, err)
		}

		tlVictimSecondContext, _ := s.digest(tlVictimSecond.HashContext)
		tlSecondContext, _ := s.digest(tlSecond.HashContext)
		tlVictimFirstContext, _ := s.digest(tlVictimFirst.HashContext)
		tlFirstContext, _ := s.digest(tlFirst.HashContext)

		add([]string{
			td.ProcessName,
			tlVictimSecond.regionsWithLockTypes() + techlog.DeadlockPairSeparator + tlSecond.regionsWithLockTypes(),
			tlVictimSecondContext + techlog.DeadlockPairSeparator + tlSecondContext,
			tlVictimFirst.regionsWithLockTypes() + techlog.DeadlockPairSeparator + tlFirst.regionsWithLockTypes(),
			tlVictimFirstContext + techlog.DeadlockPairSeparator + tlFirstContext,
		}, duration)
	}

	return nil
}

func (s *Store) tdeadlocks() ([]tdeadlock, error) {
	rows, err := s.db.Query(`
        SELECT td.id, td.event_time, td.p_process_name, td.os_thread, td.t_connectid,
               COALESCE(intersections.data, '') AS deadlock_connection_intersections,
               COALESCE(ctx.data, '') AS context
        FROM tdeadlock AS td
        LEFT JOIN strings AS intersections ON intersections.hash = td.deadlock_connection_intersections
        LEFT JOIN strings AS ctx ON ctx.hash = td.hash_context
        ORDER BY td.event_time
    `)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var deadlocks []tdeadlock
	for rows.Next() {
		var td tdeadlock
		err := rows.Scan(
			&td.ID,
			&td.EventTime,
			&td.ProcessName,
			&td.OSThread,
			&td.ConnectID,
			&td.ConnectionIntersections,
			&td.Context,
		)
		if err != nil {
			return nil, err
		}
		deadlocks = append(deadlocks, td)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}
	return deadlocks, nil
}

func (s *Store) secondTlock(td tdeadlock, connectID, waitConnectID int64, osThread *int64) (tlock, error) {
	var tl tlock
	row := s.db.QueryRow(`
        SELECT id, event_time, duration, p_process_name, os_thread, t_connectid, regions, locks, wait_connections, hash_context
        FROM tlock
        WHERE t_connectid = ? AND wait_connections = ? AND wait_connections <> ''
          AND p_process_name = ? AND event_time >= ?
          AND os_thread = COALESCE(?, os_thread)
        ORDER BY event_time, id
        LIMIT 1
    `, connectID, strconv.FormatInt(waitConnectID, 10), td.ProcessName, td.EventTime, osThread)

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
	return tl, err
}

func (s *Store) firstTlock(participant, waiting tlock, startTime, endTime int64) (tlock, error) {
	if waiting.Regions == "" || waiting.Locks == "" {
		return tlock{}, nil
	}
	waitingData := newBlockedData(waiting)

	rows, err := s.db.Query(`
        SELECT id, event_time, duration, p_process_name, os_thread, t_connectid, regions, locks, wait_connections, hash_context
        FROM tlock
        WHERE t_connectid = ? AND os_thread = ? AND p_process_name = ?
          AND event_time >= ? AND event_time < ?
        ORDER BY event_time, id
    `, participant.ConnectID, participant.OSThread, participant.ProcessName, startTime, endTime)
	if err != nil {
		return tlock{}, err
	}
	defer rows.Close()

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
		if tl.Regions != "" && tl.Locks != "" && waitingData.isBlocked(newBlockedData(tl)) {
			return tl, nil
		}
	}
	return tlock{}, rows.Err()
}

func (s *Store) transactionStart(tl tlock) (sdbl, error) {
	sl, err := s.transactionStartBefore(tl.ProcessName, tl.OSThread, tl.ConnectID, tl.EventTime)
	if errors.Is(err, sql.ErrNoRows) {
		return sdbl{}, nil
	}
	return sl, err
}

func (s *Store) transactionStartBefore(processName string, osThread, connectID, eventTime int64) (sdbl, error) {
	var sl sdbl

	row := s.db.QueryRow(`
        SELECT id, event_time, p_process_name, os_thread, t_connectid, func, hash_context
        FROM sdbl
        WHERE t_connectid = ? AND os_thread = ? AND p_process_name = ?
          AND func = ? AND event_time < ?
        ORDER BY event_time DESC, id DESC
        LIMIT 1
    `, connectID, osThread, processName, techlog.BEGIN_TRANSACTION, eventTime)

	err := row.Scan(
		&sl.ID,
		&sl.EventTime,
		&sl.ProcessName,
		&sl.OSThread,
		&sl.ConnectID,
		&sl.Func,
		&sl.HashContext,
	)
	return sl, err
}
