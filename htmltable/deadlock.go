package htmltable

import (
	_ "embed"
	"html"
	"strconv"
	"strings"
	"sync/atomic"

	oct "github.com/sdf1979/onectech-common"
)

//go:embed deadlock.css
var deadlockCSS string

const deadlockPairColumns = "<col><col class=\"oct-deadlock-hash-col\"><col><col class=\"oct-deadlock-hash-col\">"

type deadlockFilterLevel struct {
	target       int64
	visibleTotal int64
	filtered     bool
	extraShown   bool
}

func (level *deadlockFilterLevel) filterChild(count int64) bool {
	if level.filtered || level.extraShown {
		return true
	}
	if level.target > 0 {
		if level.visibleTotal >= level.target {
			level.extraShown = true
		} else {
			level.visibleTotal += count
		}
	}
	return false
}

// RenderTdeadlock группирует строки по вторым блокировкам, затем по регионам
// и контекстам первых блокировок.
func RenderTdeadlock(root *oct.Node) string {
	if root == nil || root.Agg().Score() == 0 {
		return "<p>Нет данных о взаимоблокировках.</p>\n"
	}

	const (
		processDepth = iota + 1
		secondRegionsDepth
		secondContextsDepth
		firstRegionsDepth
		firstContextsDepth
	)

	var sb strings.Builder
	sb.WriteString("<style>")
	sb.WriteString(tableCSS)
	sb.WriteString(deadlockCSS)
	sb.WriteString("</style>\n")

	writeDeadlockFilter(&sb)
	writeDeadlockTableHeader(&sb)
	sb.WriteString("<tbody>\n")
	writeDeadlockSummaryRow(&sb, "Итого", root.Agg().Score())
	sb.WriteString("</tbody>\n")

	var secondRegions string
	var groupOpen bool
	var filter [firstContextsDepth + 1]deadlockFilterLevel
	root.Walk(func(node *oct.Node, depth int) {
		if depth >= len(filter) {
			return
		}
		count := node.Agg().Score()
		// Walk перечисляет дочерние узлы по убыванию количества.
		filtered := depth > 0 && filter[depth-1].filterChild(count)
		filter[depth] = deadlockFilterLevel{target: count - count/5, filtered: filtered}

		if groupOpen && (depth == processDepth || depth == secondContextsDepth) {
			sb.WriteString("</tbody>\n")
			groupOpen = false
		}

		switch depth {
		case processDepth:
			writeDeadlockGroupStart(&sb, filtered)
			writeDeadlockSummaryRow(&sb, "Информационная база: "+node.Key(), count)
			sb.WriteString("</tbody>\n")
		case secondRegionsDepth:
			secondRegions = node.Key()
		case secondContextsDepth:
			writeDeadlockGroupStart(&sb, filtered)
			groupOpen = true
			writeDeadlockSecondRows(&sb, secondRegions, node.Key(), count)
		case firstRegionsDepth:
			writeDeadlockFirstRow(&sb, node.Key(), false, count, filtered)
		case firstContextsDepth:
			writeDeadlockFirstRow(&sb, node.Key(), true, count, filtered)
		}
	})
	if groupOpen {
		sb.WriteString("</tbody>\n")
	}
	sb.WriteString("</table></div></div>\n")

	return sb.String()
}

func writeDeadlockFilter(sb *strings.Builder) {
	filterID := "oct-filter-" + strconv.FormatUint(atomic.AddUint64(&renderSeq, 1), 10)
	sb.WriteString("<div class=\"oct-deadlock-report\">\n<input type=\"checkbox\" class=\"oct-filter-toggle oct-deadlock-filter\" id=\"")
	sb.WriteString(filterID)
	sb.WriteString("\" checked><label class=\"oct-filter oct-deadlock-filter-label\" for=\"")
	sb.WriteString(filterID)
	sb.WriteString("\">Ограничить выборку данных</label>\n")
}

func writeDeadlockFilterAttribute(sb *strings.Builder, filtered bool) {
	if filtered {
		sb.WriteString(" data-oct-deadlock-filtered")
	}
}

func writeDeadlockTableHeader(sb *strings.Builder) {
	sb.WriteString("<div class=\"oct-deadlock-scroll\"><table class=\"oct-deadlock-table\">\n")
	sb.WriteString("<colgroup>" + deadlockPairColumns + "<col class=\"oct-deadlock-total\"></colgroup>\n")
	sb.WriteString("<thead><tr><th scope=\"col\">Жертва</th><th scope=\"col\" aria-label=\"Хеш жертвы\">Хеш</th><th scope=\"col\">Источник</th><th scope=\"col\" aria-label=\"Хеш источника\">Хеш</th><th scope=\"col\">Количество</th></tr></thead>\n")
}

func writeDeadlockGroupStart(sb *strings.Builder, filtered bool) {
	sb.WriteString("<tbody class=\"oct-deadlock-group\"")
	writeDeadlockFilterAttribute(sb, filtered)
	sb.WriteString(">\n")
}

func writeDeadlockSummaryRow(sb *strings.Builder, title string, count int64) {
	sb.WriteString("<tr><th scope=\"row\" colspan=\"4\">")
	sb.WriteString(html.EscapeString(title))
	sb.WriteString("</th><td class=\"oct-deadlock-count\"><strong>")
	sb.WriteString(strconv.FormatInt(count, 10))
	sb.WriteString("</strong></td></tr>\n")
}

func writeDeadlockSecondRows(sb *strings.Builder, regions, contexts string, count int64) {
	sb.WriteString("<tr class=\"oct-deadlock-region\">")
	writeDeadlockPair(sb, regions, false)
	writeDeadlockCount(sb, count)
	sb.WriteString("</tr>\n<tr>")
	writeDeadlockPair(sb, contexts, true)
	writeDeadlockCount(sb, count)
	sb.WriteString("</tr>\n")
}

func writeDeadlockFirstRow(sb *strings.Builder, pair string, context bool, count int64, filtered bool) {
	sb.WriteString("<tr")
	if !context {
		sb.WriteString(" class=\"oct-deadlock-region oct-deadlock-first\"")
	}
	writeDeadlockFilterAttribute(sb, filtered)
	sb.WriteString(">")
	writeDeadlockPair(sb, pair, context)
	writeDeadlockCount(sb, count)
	sb.WriteString("</tr>\n")
}

func writeDeadlockCount(sb *strings.Builder, count int64) {
	sb.WriteString("<td class=\"oct-deadlock-count\">")
	sb.WriteString(strconv.FormatInt(count, 10))
	sb.WriteString("</td>")
}

func writeDeadlockPair(sb *strings.Builder, pair string, context bool) {
	victim, source, _ := strings.Cut(pair, oct.DeadlockPairSeparator)
	writeDeadlockValue(sb, victim, context)
	writeDeadlockValue(sb, source, context)
}

func writeDeadlockValue(sb *strings.Builder, value string, context bool) {
	sb.WriteString("<td>")
	switch {
	case value == "":
		sb.WriteString("<span class=\"oct-deadlock-empty\">—</span>")
	case context && len(value) > MaxCellChars:
		writeDeadlockContext(sb, value)
	default:
		sb.WriteString("<span class=\"oct-deadlock-text\">")
		sb.WriteString(html.EscapeString(value))
		sb.WriteString("</span>")
	}
	sb.WriteString("</td><td class=\"oct-td-hash\">")
	if value != "" {
		sb.WriteString(html.EscapeString(oct.HashOf(value).String()))
	}
	sb.WriteString("</td>")
}

func writeDeadlockContext(sb *strings.Builder, context string) {
	sb.WriteString("<details class=\"oct-deadlock-context\"><summary aria-label=\"Показать или скрыть полный контекст\"><span class=\"oct-deadlock-text oct-deadlock-preview\">")
	sb.WriteString(html.EscapeString(truncateUTF8(context, MaxCellChars)))
	sb.WriteString("…</span></summary><div class=\"oct-deadlock-text oct-deadlock-full\">")
	sb.WriteString(html.EscapeString(context))
	sb.WriteString("</div></details>")
}
