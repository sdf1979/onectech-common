package onectechcommon

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sdf1979/onectech-common/techlog"
)

type keyValue struct {
	Name string
	Idx  int
}

type ThreadSessionKey struct {
	OSThread   string
	TConnectID string
	SessionID  string
}

type EventLog struct {
	tm           time.Time
	name         string
	duration     int64
	nestingLevel int16
	keyOrder     []keyValue
	values       map[string][]string
}

func NewEvent(t time.Time, data []byte) *EventLog {
	e := &EventLog{}

	//Time
	tm, _ := time.Parse("04:05.000000", string(data[:12]))
	e.tm = time.Date(t.Year(), t.Month(), t.Day(),
		t.Hour(), tm.Minute(), tm.Second(), tm.Nanosecond(),
		t.Location())
	data = data[13:]

	//Duration
	idx := bytes.IndexByte(data, ',')
	if idx == -1 {
		return e
	}
	e.duration = asciiToInt64(data[:idx])
	data = data[idx+1:]

	//Name
	idx = bytes.IndexByte(data, ',')
	if idx == -1 {
		return e
	}
	e.name = string(data[:idx])
	data = data[idx+1:]

	//Nesting level
	idx = bytes.IndexByte(data, ',')
	if idx == -1 {
		return e
	}
	e.nestingLevel = asciiToInt16(data[:idx])
	data = data[idx+1:]

	e.values = make(map[string][]string)

	for {
		idx = bytes.IndexByte(data, '=')
		if idx == -1 {
			break
		}
		key := string(data[:idx])
		data = data[idx+1:]

		if len(data) > 0 && (data[0] == '\'' || data[0] == '"') {
			escChar := data[0]
			idx = findInEscapedString(data, escChar)
		} else {
			idx = bytes.IndexByte(data, ',')
		}
		if idx == -1 {
			idx = bytes.IndexByte(data, '\r')
			if idx == -1 {
				idx = bytes.IndexByte(data, '\n')
			}
			if idx == -1 {
				break
			}
		}
		value := e.values[key]
		e.keyOrder = append(e.keyOrder, keyValue{key, len(value)})
		value = append(value, string(data[:idx]))
		e.values[key] = value
		data = data[idx+1:]
	}

	return e
}

func (e *EventLog) Time() time.Time {
	return e.tm
}

func (e *EventLog) Name() string {
	return e.name
}

func (e *EventLog) Duration() int64 {
	return e.duration
}

func (e *EventLog) NestingLevel() int16 {
	return e.nestingLevel
}

func (e *EventLog) Value(key string) string {
	v := e.values[key]
	if v == nil {
		return ""
	}

	if key == techlog.P_PROCESS_NAME {
		return v[0]
	}

	return v[len(v)-1]
}

func (e *EventLog) IsDbLock() bool {
	if e.name == "EXCP" && e.Value("Exception") == "DataBaseException" && strings.Contains(e.Value("Descr"), "Lock request time out period exceeded") {
		return true
	}
	return false
}

func (e *EventLog) CallContext() string {
	if e.Name() == techlog.CALL && (e.Value(techlog.PROCESS) == techlog.RPHOST || e.Value(techlog.PROCESS) == techlog.RMNGR) {
		context := e.Value(techlog.CONTEXT)
		if context == "" {
			context = fmt.Sprintf("%s.%s.%s", e.Value(techlog.FUNC), e.Value(techlog.MODULE), e.Value(techlog.METHOD))
		}
		if strings.HasSuffix(context, "..") || strings.HasPrefix(context, "..") {
			return ""
		}
		return context
	}
	return ""
}

func (e *EventLog) Context() string {
	return TrimQuotedString(e.Value(techlog.CONTEXT))
}

func (e *EventLog) Descr() string {
	return TrimQuotedString(e.Value(techlog.DESCR))
}

func (e *EventLog) ThreadSessionKey() ThreadSessionKey {
	return ThreadSessionKey{OSThread: e.Value(techlog.OS_THREAD), TConnectID: e.Value(techlog.T_CONNECT_ID), SessionID: e.Value(techlog.SESSION_ID)}
}

func (e *EventLog) Int64Or(name string, def int64) int64 {
	v, err := strconv.ParseInt(e.Value(name), 10, 64)
	if err != nil {
		return def
	}
	return v
}

func (e EventLog) String() string {
	var sb strings.Builder

	sb.WriteString(e.tm.Format("06010215:04:05.000000"))
	sb.WriteString("-")
	sb.WriteString(strconv.FormatInt(e.duration, 10))
	sb.WriteString(",")
	sb.WriteString(e.name)
	sb.WriteString(",")
	sb.WriteString(strconv.FormatInt(int64(e.nestingLevel), 10))

	for _, key := range e.keyOrder {
		sb.WriteString(",")
		sb.WriteString(key.Name)
		sb.WriteString("=")
		sb.WriteString(e.values[key.Name][key.Idx])
	}

	return sb.String()
}

func asciiToInt64(data []byte) int64 {
	var n int64
	for _, ch := range data {
		n = n*10 + int64(ch-'0')
	}
	return n
}

func asciiToInt16(data []byte) int16 {
	var n int16
	for _, ch := range data {
		n = n*10 + int16(ch-'0')
	}
	return n
}

func findInEscapedString(data []byte, v byte) int {
	set := string([]byte{v, ',', '\r', '\n'})
	inside := false
	start := 0
	for {
		var idx int
		if inside {
			idx = bytes.IndexByte(data[start:], v)
		} else {
			idx = bytes.IndexAny(data[start:], set)
		}
		if idx == -1 {
			break
		}
		pos := start + idx
		b := data[pos]
		if b == v {
			inside = !inside
			start = pos + 1
		} else {
			if !inside {
				return pos
			}
			start = pos + 1
		}
	}
	return -1
}

/*func findInEscapedStringOld(data []byte, v byte, stack *stackEscapedString) int {
	*stack = (*stack)[:0]
	for idx := 0; idx < len(data); idx++ {
		if data[idx] == v {
			stack.Toggle(v)
		} else if (data[idx] == ',' || data[idx] == '\r' || data[idx] == '\n') && stack.IsEmpty() {
			return idx
		}
	}
	return -1
}*/
