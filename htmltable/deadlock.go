package htmltable

import (
	_ "embed"
	"html"
	"strconv"
	"strings"
	"sync/atomic"

	oct "github.com/sdf1979/onectech-common"
	"github.com/sdf1979/onectech-common/techlog"
)

//go:embed deadlock.css
var deadlockCSS string

type lockFilterLevel struct {
	target       int64
	visibleTotal int64
	filtered     bool
	extraShown   bool
}

func (level *lockFilterLevel) filterChild(count int64) bool {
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
	var total int64
	showDuration := true
	if root != nil {
		total = root.Agg().Score()
		showDuration = transactionAverage(root) != ""
	}

	var sb strings.Builder
	layout := lockTableLayout{showDuration: showDuration}
	writeLockTableStart(&sb, total != 0, layout)
	sb.WriteString("<tbody>\n")
	writeLockSummaryRow(&sb, "Итого", total, layout)
	sb.WriteString("</tbody>\n")
	if total == 0 {
		sb.WriteString("</table></div></div>\n")
		return sb.String()
	}

	const (
		processDepth = iota + 1
		secondRegionsDepth
		secondContextsDepth
		firstRegionsDepth
		firstContextsDepth
	)

	var secondRegions string
	var groupOpen bool
	var filter [firstContextsDepth + 1]lockFilterLevel
	root.Walk(func(node *oct.Node, depth int) {
		if depth >= len(filter) {
			return
		}
		count := node.Agg().Score()
		// Walk перечисляет дочерние узлы по убыванию количества.
		filtered := depth > 0 && filter[depth-1].filterChild(count)
		filter[depth] = lockFilterLevel{target: count - count/5, filtered: filtered}

		if groupOpen && (depth == processDepth || depth == secondContextsDepth) {
			sb.WriteString("</tbody>\n")
			groupOpen = false
		}

		switch depth {
		case processDepth:
			writeLockGroupStart(&sb, filtered)
			writeLockSummaryRow(&sb, "Информационная база: "+node.Key(), count, layout)
			sb.WriteString("</tbody>\n")
		case secondRegionsDepth:
			secondRegions = node.Key()
		case secondContextsDepth:
			writeLockGroupStart(&sb, filtered)
			groupOpen = true
			writeDeadlockSecondRows(&sb, secondRegions, node.Key(), count, transactionAverage(node))
		case firstRegionsDepth:
			writeDeadlockFirstRow(&sb, node.Key(), false, count, filtered, transactionAverage(node))
		case firstContextsDepth:
			writeDeadlockFirstRow(&sb, node.Key(), true, count, filtered, transactionAverage(node))
		}
	})
	if groupOpen {
		sb.WriteString("</tbody>\n")
	}
	sb.WriteString("</table></div></div>\n")

	return sb.String()
}

type lockTableLayout struct {
	showDuration bool
	showModes    bool
}

func writeLockTableStart(sb *strings.Builder, showFilter bool, layout lockTableLayout) {
	sb.WriteString("<style>")
	sb.WriteString(tableCSS)
	sb.WriteString(deadlockCSS)
	sb.WriteString("</style>\n")

	sb.WriteString("<div class=\"oct-deadlock-report\">\n")
	if showFilter {
		filterID := "oct-filter-" + strconv.FormatUint(atomic.AddUint64(&renderSeq, 1), 10)
		sb.WriteString("<input type=\"checkbox\" class=\"oct-filter-toggle oct-deadlock-filter\" id=\"")
		sb.WriteString(filterID)
		sb.WriteString("\" checked><label class=\"oct-filter oct-deadlock-filter-label\" for=\"")
		sb.WriteString(filterID)
		sb.WriteString("\">Ограничить выборку данных</label>\n")
	}

	sb.WriteString("<div class=\"oct-deadlock-scroll\"><table class=\"oct-deadlock-table\">\n")
	sb.WriteString("<colgroup><col>")
	if layout.showModes {
		sb.WriteString(`<col style="width: 4rem">`)
	}
	sb.WriteString("<col class=\"oct-deadlock-hash-col\"><col>")
	if layout.showDuration {
		sb.WriteString("<col style=\"width: 10rem\">")
	}
	if layout.showModes {
		sb.WriteString(`<col style="width: 4rem">`)
	}
	sb.WriteString("<col class=\"oct-deadlock-hash-col\"><col class=\"oct-deadlock-total\"></colgroup>\n")
	sb.WriteString("<thead><tr><th scope=\"col\">Жертва</th>")
	if layout.showModes {
		sb.WriteString(`<th scope="col" aria-label="Тип блокировки жертвы">Тип</th>`)
	}
	sb.WriteString("<th scope=\"col\" aria-label=\"Хеш жертвы\">Хеш</th><th scope=\"col\">Источник</th>")
	if layout.showDuration {
		sb.WriteString("<th scope=\"col\">Средняя длительность транзакции, сек.</th>")
	}
	if layout.showModes {
		sb.WriteString(`<th scope="col" aria-label="Тип блокировки источника">Тип</th>`)
	}
	sb.WriteString("<th scope=\"col\" aria-label=\"Хеш источника\">Хеш</th><th scope=\"col\">Количество</th></tr></thead>\n")
}

func writeLockFilterAttribute(sb *strings.Builder, filtered bool) {
	if filtered {
		sb.WriteString(" data-oct-deadlock-filtered")
	}
}

func writeLockGroupStart(sb *strings.Builder, filtered bool) {
	sb.WriteString("<tbody class=\"oct-deadlock-group\"")
	writeLockFilterAttribute(sb, filtered)
	sb.WriteString(">\n")
}

func writeLockSummaryRow(sb *strings.Builder, title string, count int64, layout lockTableLayout) {
	columns := 4
	if layout.showDuration {
		columns++
	}
	if layout.showModes {
		columns += 2
	}
	sb.WriteString(`<tr><th scope="row" colspan="`)
	sb.WriteString(strconv.Itoa(columns))
	sb.WriteString(`">`)
	sb.WriteString(html.EscapeString(title))
	sb.WriteString("</th><td class=\"oct-deadlock-count\"><strong>")
	sb.WriteString(strconv.FormatInt(count, 10))
	sb.WriteString("</strong></td></tr>\n")
}

func writeDeadlockSecondRows(sb *strings.Builder, regions, contexts string, count int64, average string) {
	sb.WriteString("<tr class=\"oct-deadlock-region\">")
	writeDeadlockPair(sb, regions, false, average)
	writeLockCount(sb, count)
	sb.WriteString("</tr>\n<tr>")
	writeDeadlockPair(sb, contexts, true, average)
	writeLockCount(sb, count)
	sb.WriteString("</tr>\n")
}

func writeDeadlockFirstRow(sb *strings.Builder, pair string, context bool, count int64, filtered bool, average string) {
	sb.WriteString("<tr")
	if !context {
		sb.WriteString(" class=\"oct-deadlock-region oct-deadlock-first\"")
	}
	writeLockFilterAttribute(sb, filtered)
	sb.WriteString(">")
	writeDeadlockPair(sb, pair, context, average)
	writeLockCount(sb, count)
	sb.WriteString("</tr>\n")
}

func writeLockCount(sb *strings.Builder, count int64) {
	sb.WriteString("<td class=\"oct-deadlock-count\">")
	sb.WriteString(strconv.FormatInt(count, 10))
	sb.WriteString("</td>")
}

func writeDeadlockPair(sb *strings.Builder, pair string, context bool, average string) {
	victim, source, _ := strings.Cut(pair, techlog.DeadlockPairSeparator)
	writeLockValue(sb, victim, oct.HashOf(victim).String(), context, false, nil)
	var averageCell *string
	if average != "" {
		averageCell = &average
	}
	writeLockValue(sb, source, oct.HashOf(source).String(), context, false, averageCell)
}

// average == nil пропускает колонку, а указатель на пустую строку оставляет пустую ячейку.
func writeLockValue(sb *strings.Builder, value, hash string, expandable, spanGroup bool, average *string) {
	writeLockValueWithMode(sb, value, hash, expandable, spanGroup, average, nil)
}

// mode == nil пропускает колонку типа. В строках контекста она остаётся пустой.
func writeLockValueWithMode(sb *strings.Builder, value, hash string, expandable, spanGroup bool, average, mode *string) {
	rowspan := ""
	if spanGroup {
		// Нулевой rowspan объединяет ячейки до конца текущего tbody.
		rowspan = ` rowspan="0"`
	}
	sb.WriteString("<td")
	sb.WriteString(rowspan)
	sb.WriteByte('>')
	switch {
	case value == "":
		sb.WriteString("<span class=\"oct-deadlock-empty\">—</span>")
	case expandable && len(value) > MaxCellChars:
		writeLockText(sb, value)
	default:
		sb.WriteString("<span class=\"oct-deadlock-text\">")
		sb.WriteString(html.EscapeString(value))
		sb.WriteString("</span>")
	}
	sb.WriteString("</td>")
	if average != nil {
		sb.WriteString("<td class=\"oct-deadlock-count\">")
		sb.WriteString(*average)
		sb.WriteString("</td>")
	}
	if mode != nil {
		sb.WriteString(`<td class="oct-deadlock-count">`)
		sb.WriteString(html.EscapeString(*mode))
		sb.WriteString("</td>")
	}
	sb.WriteString(`<td class="oct-td-hash"`)
	sb.WriteString(rowspan)
	sb.WriteByte('>')
	if value != "" {
		sb.WriteString(html.EscapeString(hash))
	}
	sb.WriteString("</td>")
}

func writeLockText(sb *strings.Builder, value string) {
	sb.WriteString("<details class=\"oct-deadlock-context\"><summary aria-label=\"Показать или скрыть полный текст\"><span class=\"oct-deadlock-text oct-deadlock-preview\">")
	sb.WriteString(html.EscapeString(truncateUTF8(value, MaxCellChars)))
	sb.WriteString("…</span></summary><div class=\"oct-deadlock-text oct-deadlock-full\">")
	sb.WriteString(html.EscapeString(value))
	sb.WriteString("</div></details>")
}
