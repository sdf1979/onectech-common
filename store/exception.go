package store

import (
	"database/sql"
	"encoding/json"

	"github.com/sdf1979/onectech-common/techlog"
)

func (s *Store) saveException(event Event) error {
	var context sql.NullInt64
	if text := s.trimQuotedString(event.Value(techlog.CONTEXT)); text != "" {
		hash, err := s.hashText(text)
		if err != nil {
			return err
		}
		context = sql.NullInt64{Int64: hash, Valid: true}
	}

	level := s.trimQuotedString(event.Value(techlog.LEVEL))
	exception := s.trimQuotedString(event.Value(techlog.EXCEPTION))
	descr := s.trimQuotedString(event.Value(techlog.DESCR))
	// Общий порядок CALL, Context и EXCP при совпадении времени событий.
	s.callEventID++
	_, err := s.stmtInsertException.Exec(
		s.callEventID, event.Time().UnixMicro(),
		event.Value(techlog.OS_THREAD), event.Value(techlog.T_CONNECT_ID), event.Value(techlog.SESSION_ID),
		event.Value(techlog.P_PROCESS_NAME), exception,
		sql.NullString{String: level, Valid: level != ""}, event.Value(techlog.USR),
		context, descr, normalizedDescription(exception, descr),
	)
	return err
}

// ExceptionAnalysis передаёт до четырёх описаний и сумму остальных для каждого контекста.
func (s *Store) ExceptionAnalysis(add func(path []string, count int64, remainder bool)) error {
	return s.ExceptionGroups(func(path []string, context, descr string, count int64, remainder bool) {
		if context == "" {
			context = "Без контекста"
		}
		add(append(path, context, descr), count, remainder)
	})
}

// ExceptionGroups передаёт путь до типа исключения и отдельно найденный контекст.
func (s *Store) ExceptionGroups(add func(path []string, context, descr string, count int64, remainder bool)) error {
	var exists, hasLevel, hasNormalizedDescr bool
	err := s.db.QueryRow(`SELECT COUNT(*) > 0,
		COUNT(*) FILTER (WHERE name = 'level') > 0,
		COUNT(*) FILTER (WHERE name = 'descr_normalized') > 0
		FROM pragma_table_info('exceptions')`).Scan(&exists, &hasLevel, &hasNormalizedDescr)
	if err != nil || !exists {
		return err
	}

	// Уровень присутствует во всём журнале или отсутствует во всём журнале.
	// В старых базах столбца level нет.
	if hasLevel {
		err = s.db.QueryRow(`SELECT COALESCE((
			SELECT level IS NOT NULL FROM exceptions ORDER BY id LIMIT 1
		), 0)`).Scan(&hasLevel)
		if err != nil {
			return err
		}
	}
	levelColumn := "NULL"
	if hasLevel {
		levelColumn = "e.level"
	}

	descrExpr := "e.descr"
	if hasNormalizedDescr {
		descrExpr = "COALESCE(e.descr_normalized, e.descr)"
	}

	// Передаём весь список одним параметром независимо от числа исключений.
	excluded, err := json.Marshal(excludedReportExceptions)
	if err != nil {
		return err
	}

	// Первый следующий Context относится только к последнему ожидающему EXCP в сеансе.
	rows, err := s.db.Query(`
		WITH included AS NOT MATERIALIZED (
			SELECT * FROM exceptions
			WHERE instr(descr, 'Выполнение оператора KILL не привело к ошибке СУБД') = 0
			  AND instr(descr, 'Сеанс работы завершен администратором') = 0
			  AND instr(descr, 'Сеанс отсутствует или удален') = 0
		), resolved AS (
			SELECT e.p_process_name, `+levelColumn+` AS level, e.exception, `+descrExpr+` AS descr,
			       CASE WHEN e.hash_context IS NOT NULL OR e.usr = '' THEN e.hash_context
			       ELSE (
			           SELECT CASE WHEN NOT EXISTS (
			               SELECT 1 FROM included AS later
			               WHERE later.hash_context IS NULL AND later.usr <> ''
			                 AND later.os_thread = e.os_thread AND later.t_connectid = e.t_connectid
			                 AND later.session_id = e.session_id
			                 AND (later.event_time, later.id) > (e.event_time, e.id)
			                 AND (later.event_time, later.id) < (x.event_time, x.id)
			           ) THEN x.hash_context END
			           FROM contexts AS x
			           WHERE x.os_thread = e.os_thread AND x.t_connectid = e.t_connectid
			             AND x.session_id = e.session_id
			             AND (x.event_time, x.id) > (e.event_time, e.id)
			           ORDER BY x.event_time, x.id LIMIT 1
			       ) END AS hash_context
			FROM included AS e
		), grouped AS (
			SELECT r.p_process_name, r.level, r.exception, COALESCE(s.data, '') AS context,
			       r.descr, COUNT(*) AS occurrences
			FROM resolved AS r
			LEFT JOIN strings AS s ON s.hash = r.hash_context
			WHERE NOT (r.exception = 'SeanceContextException' AND r.descr = '')
			  AND r.exception NOT IN (SELECT value FROM json_each(?) WHERE type = 'text')
			GROUP BY r.p_process_name, r.level, r.exception, context, r.descr
		), ranked AS (
			SELECT *, ROW_NUMBER() OVER (
				PARTITION BY p_process_name, level, exception, context ORDER BY occurrences DESC, descr
			) AS position
			FROM grouped
		)
		SELECT p_process_name, level, exception, context,
		       CASE WHEN position > 4 THEN 'Прочее' ELSE descr END AS label,
		       SUM(occurrences), position > 4 AS remainder
		FROM ranked
		GROUP BY p_process_name, level, exception, context, remainder, label
	`, string(excluded))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var process, exception, context, descr string
		var level sql.NullString
		var count int64
		var remainder bool
		if err := rows.Scan(&process, &level, &exception, &context, &descr, &count, &remainder); err != nil {
			return err
		}
		if hasLevel {
			add([]string{process, level.String, exception}, context, descr, count, remainder)
		} else {
			add([]string{process, exception}, context, descr, count, remainder)
		}
	}
	return rows.Err()
}
