package store

import (
	"database/sql"
	"fmt"
	"strconv"

	"github.com/sdf1979/onectech-common/techlog"
)

func (s *Store) saveCall(event Event) error {
	var context, method sql.NullInt64
	if text := event.Value(techlog.CONTEXT); text != "" {
		hash, err := s.hashText(text)
		if err != nil {
			return err
		}
		context = sql.NullInt64{Int64: hash, Valid: true}
	} else if call, ok := event.(interface{ CallContext() string }); ok {
		// Для CALL без Context сохраняем запасное имя Func.Module.Method.
		if name := call.CallContext(); name != "" {
			hash, err := s.hashText(name)
			if err != nil {
				return err
			}
			method = sql.NullInt64{Int64: hash, Valid: true}
		}
	}

	cpuTime, err := strconv.ParseInt(event.Value(techlog.CPU_TIME), 10, 64)
	if err != nil {
		cpuTime = 0
	}
	memoryPeak, err := strconv.ParseInt(event.Value(techlog.MEMORY_PEAK), 10, 64)
	if err != nil {
		memoryPeak = 0
	}
	s.callEventID++
	_, err = s.stmtInsertCall.Exec(
		s.callEventID, event.Time().UnixMicro(),
		event.Value(techlog.OS_THREAD), event.Value(techlog.T_CONNECT_ID), event.Value(techlog.SESSION_ID),
		event.Value(techlog.P_PROCESS_NAME), context, method, event.Duration(), cpuTime, memoryPeak,
	)
	return err
}

func (s *Store) saveContext(event Event) error {
	hash, err := s.hashString(event.Value(techlog.CONTEXT))
	if err != nil {
		return err
	}
	s.callEventID++
	_, err = s.stmtInsertContext.Exec(
		s.callEventID, event.Time().UnixMicro(),
		event.Value(techlog.OS_THREAD), event.Value(techlog.T_CONNECT_ID), event.Value(techlog.SESSION_ID),
		hash,
	)
	return err
}

// CallAnalysis передаёт суммарные показатели вызовов по информационной базе и контексту.
func (s *Store) CallAnalysis(add func(path []string, count, duration, cpuTime, memoryPeak int64)) error {
	var exists bool
	err := s.db.QueryRow(`SELECT EXISTS (
		SELECT 1 FROM main.sqlite_schema WHERE type = 'table' AND name = 'calls'
	)`).Scan(&exists)
	if err != nil || !exists {
		return err
	}

	// При одинаковом времени порядок CALL и CONTEXT задаёт общий для двух таблиц id.
	// Если до CONTEXT было несколько CALL без контекста, он относится к последнему.
	rows, err := s.db.Query(`
		WITH resolved AS (
			SELECT c.p_process_name, c.duration, c.cpu_time, c.memory_peak,
			       COALESCE(c.hash_context, (
			           SELECT CASE WHEN NOT EXISTS (
			                 SELECT 1 FROM calls AS later
			                 WHERE later.hash_context IS NULL
			                   AND later.os_thread = c.os_thread AND later.t_connectid = c.t_connectid
			                   AND later.session_id = c.session_id
			                   AND (later.event_time, later.id) > (c.event_time, c.id)
			                   AND (later.event_time, later.id) < (x.event_time, x.id)
			           ) THEN x.hash_context END
			           FROM contexts AS x
			           WHERE x.os_thread = c.os_thread AND x.t_connectid = c.t_connectid
			             AND x.session_id = c.session_id
			             AND (x.event_time, x.id) > (c.event_time, c.id)
			           ORDER BY x.event_time, x.id LIMIT 1
			       ), c.hash_method) AS hash_context
			FROM calls AS c
		), grouped AS (
			SELECT p_process_name, hash_context, COUNT(*) AS executions,
			       SUM(duration) AS duration, SUM(cpu_time) AS cpu_time, SUM(memory_peak) AS memory_peak
			FROM resolved
			WHERE hash_context IS NOT NULL
			GROUP BY p_process_name, hash_context
		)
		SELECT g.p_process_name, s.data, g.executions, g.duration, g.cpu_time, g.memory_peak
		FROM grouped AS g
		JOIN strings AS s ON s.hash = g.hash_context
		WHERE s.data <> ''
	`)
	if err != nil {
		return fmt.Errorf("read call groups: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var process, context string
		var count, duration, cpuTime, memoryPeak int64
		if err := rows.Scan(&process, &context, &count, &duration, &cpuTime, &memoryPeak); err != nil {
			return fmt.Errorf("scan call group: %w", err)
		}
		add([]string{process, context}, count, duration, cpuTime, memoryPeak)
	}
	return rows.Err()
}
