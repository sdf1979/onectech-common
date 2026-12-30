package store

import (
	"fmt"
	"hash/crc64"
	"unsafe"
)

func (s *Store) hashString(context string) (int64, error) {
	return s.hashText(s.trimQuotedString(context))
}

func (s *Store) hashText(text string) (int64, error) {
	data := unsafe.Slice(unsafe.StringData(text), len(text))
	hash := int64(crc64.Checksum(data, s.crc64Table))
	if _, ok := s.cache[hash]; !ok {
		if err := s.insertString(hash, text); err != nil {
			return 0, fmt.Errorf("error writing string to the database:%w", err)
		}
		s.cache[hash] = text
	}
	return hash, nil
}

func (s *Store) hashQuery(query, typeDb string) (int64, error) {
	queryTrim := s.trimQuotedString(query)
	digest := s.normalizeQuery(queryTrim, typeDb)
	data := unsafe.Slice(unsafe.StringData(digest), len(digest))
	hash := int64(crc64.Checksum(data, s.crc64Table))
	if _, ok := s.cacheQuery[hash]; !ok {
		if err := s.insertQueryString(hash, queryTrim, digest); err != nil {
			return 0, fmt.Errorf("error writing hash query to the database:%w", err)
		}
		s.cacheQuery[hash] = queryTrim
	}
	return hash, nil
}

func (s *Store) digest(hash int64) (string, error) {
	if data, ok := s.cache[hash]; !ok {
		str, err := s.selectString(hash)
		if err != nil {
			return data, err
		}
		s.cache[hash] = str
		return str, nil
	} else {
		return data, nil
	}
}

func (s *Store) insertString(hash int64, context string) error {
	_, err := s.stmtInsertString.Exec(hash, context)
	return err
}

func (s *Store) insertQueryString(hash int64, query, digest string) error {
	_, err := s.stmtInsertQueryHash.Exec(hash, query, digest)
	return err
}

func (s *Store) selectString(hash int64) (string, error) {
	var data string
	row := s.db.QueryRow(`SELECT data FROM strings WHERE hash = ?`, hash)

	err := row.Scan(
		&data,
	)
	if err != nil {
		return data, err
	}
	return data, nil
}
