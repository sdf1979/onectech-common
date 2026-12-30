package store

import "fmt"

// QueryAnalysis передаёт суммарные показатели по каждой группе запросов.
func (s *Store) QueryAnalysis(minDurationUS int64, add func(path []string, count, duration, rows int64)) error {
	var hasRowsCount bool
	err := s.db.QueryRow(`
		SELECT EXISTS (
			SELECT 1 FROM pragma_table_info('queries') WHERE name = 'rows_count'
		)
	`).Scan(&hasRowsCount)
	if err != nil {
		return fmt.Errorf("check queries schema: %w", err)
	}

	// В старых базах количество строк не сохранялось.
	rowsTotal := "0"
	if hasRowsCount {
		rowsTotal = "SUM(rows_count)"
	}
	query := fmt.Sprintf(`
		WITH grouped AS (
			SELECT p_process_name, hash_query, hash_context,
			       COUNT(*) AS executions, SUM(duration) AS duration, %s AS rows_total
			FROM queries
			WHERE duration >= ?
			GROUP BY p_process_name, hash_query, hash_context
		)
		SELECT g.p_process_name, h.digest, c.data, g.executions, g.duration, g.rows_total
		FROM grouped AS g
		JOIN hash_queries AS h ON h.hash = g.hash_query
		JOIN strings AS c ON c.hash = g.hash_context
		WHERE h.data <> '' AND c.data <> ''
	`, rowsTotal)
	rows, err := s.db.Query(query, minDurationUS)
	if err != nil {
		return fmt.Errorf("read query groups: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var process, digest, context string
		var count, duration, rowCount int64
		if err := rows.Scan(&process, &digest, &context, &count, &duration, &rowCount); err != nil {
			return fmt.Errorf("scan query group: %w", err)
		}
		add([]string{process, digest, context}, count, duration, rowCount)
	}
	return rows.Err()
}
