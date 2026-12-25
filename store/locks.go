package store

import (
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/sdf1979/onectech-common/techlog"
)

type tlock struct {
	ID              int64
	EventTime       int64
	Duration        int64
	ProcessName     string
	OSThread        int64
	ConnectID       int64
	Regions         string
	Locks           string
	WaitConnections string
	HashContext     int64
}

func (tl tlock) regionsWithLockTypes() string {
	fields := strings.FieldsFunc(tl.Locks, func(r rune) bool {
		return r == ',' || unicode.IsSpace(r)
	})
	lockTypes := make(map[string]string)
	for i := 1; i < len(fields); i++ {
		switch fields[i] {
		case techlog.SHARED, techlog.EXCLUSIVE:
			lockTypes[fields[i-1]] = fields[i]
		}
	}

	var result []string
	for region := range strings.SplitSeq(tl.Regions, ",") {
		region = strings.TrimSpace(region)
		if region == "" {
			continue
		}
		lockType, ok := lockTypes[region]
		if !ok {
			lockType = "Unknow"
		}
		result = append(result, region+" "+lockType)
	}
	return strings.Join(result, ", ")
}

type sdbl struct {
	ID          int64
	EventTime   int64
	ProcessName string
	OSThread    int64
	ConnectID   int64
	Func        string
	HashContext int64
}

type blockedDataRegion struct {
	region   string
	lockType string
	data     []map[string]string
}

func newBlockedDataRegion(data string) *blockedDataRegion {
	const spaces = " \t\r\n"
	const separators = spaces + ","
	readWord := func(input string) (word, rest string) {
		end := strings.IndexAny(input, separators)
		if end < 0 {
			return input, ""
		}
		return input[:end], strings.TrimLeft(input[end:], spaces)
	}

	b := &blockedDataRegion{
		data: make([]map[string]string, 0),
	}
	rest := strings.TrimLeft(data, spaces)
	for {
		region, tail := readWord(rest)
		mode, tail := readWord(tail)
		if region == "" || mode == "" {
			panic(fmt.Sprintf("newBlockedDataRegion: expected region and lock mode at %q", rest))
		}

		fields := make(map[string]string)
		rest = tail
		for rest != "" && rest[0] != ',' {
			equal := strings.IndexAny(rest, separators+"=")
			if equal <= 0 || rest[equal] != '=' {
				panic(fmt.Sprintf("newBlockedDataRegion: expected field name and '=' at %q", rest))
			}

			name, value := rest[:equal], rest[equal+1:]
			end, ok := lockValueEnd(value, separators)
			if !ok {
				panic(fmt.Sprintf("newBlockedDataRegion: unclosed quote in field %q: %q", name, value))
			}
			tail = value[end:]
			rest = strings.TrimLeft(tail, spaces)
			if tail != "" && tail[0] != ',' && tail == rest {
				panic(fmt.Sprintf("newBlockedDataRegion: expected a separator after field %q at %q", name, tail))
			}
			fields[name] = value[:end]
		}

		b.region = region
		b.lockType = mode
		b.data = append(b.data, fields)
		if rest == "" {
			return b
		}
		rest = strings.TrimLeft(rest[1:], spaces)
	}
}

// lockValueEnd preserves the original value, including any quotes and escapes.
func lockValueEnd(value, separators string) (int, bool) {
	unescaped := strings.TrimLeft(value, "\\")
	if unescaped == "" || (unescaped[0] != '"' && unescaped[0] != '\'') {
		if end := strings.IndexAny(value, separators); end >= 0 {
			return end, true
		}
		return len(value), true
	}

	quote := unescaped[0]
	escapeWidth := len(value) - len(unescaped)
	start := escapeWidth + 1
	delimiter := value[:start]
	for i := start; i < len(value); i++ {
		if value[i] != quote {
			continue
		}
		backslashes := 0
		for j := i - 1; j >= start && value[j] == '\\'; j-- {
			backslashes++
		}
		if escapeWidth == 0 && backslashes%2 != 0 || escapeWidth > 0 && backslashes != escapeWidth {
			continue
		}
		if strings.HasPrefix(value[i+1:], delimiter) {
			i += len(delimiter)
			continue
		}
		return i + 1, true
	}
	return 0, false
}

type blockedData struct {
	data map[string]*blockedDataRegion
}

func newBlockedData(tl tlock) *blockedData {
	bd := &blockedData{
		data: make(map[string]*blockedDataRegion),
	}

	regions := []struct {
		region   string
		idxStart int
		idxEnd   int
	}{}

	// Расчет начального и завершающего индекса в Locks по регионам блокировки
	for reg := range strings.SplitSeq(tl.Regions, ",") {
		regions = append(regions, struct {
			region   string
			idxStart int
			idxEnd   int
		}{reg, strings.Index(tl.Locks, reg), 0})
	}
	sort.Slice(regions, func(i, j int) bool {
		return regions[i].idxStart < regions[j].idxStart
	})
	for i := 0; i < len(regions)-1; i++ {
		regions[i].idxEnd = regions[i+1].idxStart - 1
	}
	regions[len(regions)-1].idxEnd = len(tl.Locks)

	// Обход регионов с получением заблокированных данных
	for _, reg := range regions {
		blockedDataRegion := newBlockedDataRegion(tl.Locks[reg.idxStart:reg.idxEnd])
		bd.data[reg.region] = blockedDataRegion
	}

	return bd
}

func (bdVictim *blockedData) isBlocked(bdSource *blockedData) bool {
	for _, bdrVictim := range bdVictim.data {
		bdrSource, ok := bdSource.data[bdrVictim.region]
		if !ok {
			continue
		}
		if bdrVictim.lockType == techlog.SHARED && bdrSource.lockType == techlog.SHARED {
			continue
		}

		for _, dVictim := range bdrVictim.data {
			for _, dSource := range bdrSource.data {
				numberMatches := 0
				for keyVictim, valueVictim := range dVictim {
					valueSource, ok := dSource[keyVictim]
					if !ok {
						return true
					}
					if valueVictim == valueSource {
						numberMatches++
					}
				}
				if numberMatches == len(dVictim) {
					return true
				}
			}
		}

		for _, dVictim := range bdrVictim.data {
			for _, dSource := range bdrSource.data {
				numberMatches := 0
				for keyVictim, valueVictim := range dVictim {
					valueSource, ok := dSource[keyVictim]
					if !ok {
						return true
					}
					if valueVictim == valueSource {
						numberMatches++
					}
				}
				if numberMatches == len(dVictim) {
					return true
				}
			}
		}
	}
	return false
}
