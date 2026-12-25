package htmltable

import (
	"strings"

	oct "github.com/sdf1979/onectech-common"
	agg "github.com/sdf1979/onectech-common/aggregator"
	"github.com/sdf1979/onectech-common/store"
)

// RenderTtimeout группирует таймауты по парам пространств и типов блокировок.
// Внутри пары контекст жертвы и его хеш объединяются по строкам источников.
// Из opts используется порог HashLevel для уровней исходного дерева.
func RenderTtimeout(root *oct.Node, opts Options) string {
	return renderLockPairs(root, opts, "Нет данных о таймаутах.")
}

// RenderDblock группирует блокировки СУБД по информационным базам, объектам и парам контекстов.
func RenderDblock(root *oct.Node) string {
	return renderLockPairs(root, Options{HashLevel: 2}, "Нет данных о блокировках СУБД.")
}

const (
	databaseDepth = iota + 1
	victimDepth
	victimContextDepth
	sourceDepth
	sourceContextDepth
)

func renderLockPairs(root *oct.Node, opts Options, emptyMessage string) string {
	if root == nil || root.Agg().Score() == 0 {
		return "<p>" + emptyMessage + "</p>\n"
	}

	var sb strings.Builder
	_, showDuration := root.Agg().(*agg.TransactionCounter)
	writeLockTableStart(&sb, true, showDuration)
	sb.WriteString("<tbody>\n")
	writeLockSummaryRow(&sb, "Итого", root.Agg().Score(), showDuration)
	sb.WriteString("</tbody>\n")

	var victim, sources *oct.Node
	var victimContext, source string
	var filter [victimDepth + 1]lockFilterLevel
	flushPairs := func() {
		if victim != nil {
			writeLockPairs(&sb, victim, sources, filter[victimDepth].filtered, opts)
			victim = nil
		}
	}
	root.Walk(func(node *oct.Node, depth int) {
		count := node.Agg().Score()
		if depth <= victimDepth {
			flushPairs()
			filtered := depth > 0 && filter[depth-1].filterChild(count)
			filter[depth] = lockFilterLevel{target: count - count/5, filtered: filtered}
		}

		switch depth {
		case databaseDepth:
			writeLockGroupStart(&sb, filter[depth].filtered)
			writeLockSummaryRow(&sb, "Информационная база: "+node.Key(), count, showDuration)
			sb.WriteString("</tbody>\n")
		case victimDepth:
			victim = node
			// Сначала группируем по источнику, затем по контекстам жертвы и источника.
			sources = oct.NewNode(node.Agg().Clone())
		case victimContextDepth:
			victimContext = node.Key()
		case sourceDepth:
			source = node.Key()
		case sourceContextDepth:
			update := agg.UpdateContext{Count: count}
			if counter, ok := node.Agg().(*agg.TransactionCounter); ok {
				update.Duration = counter.DurationSum
				update.DurationCount = counter.DurationCount
			}
			sources.Insert([]string{source, victimContext, node.Key()}, update)
		}
	})
	flushPairs()
	sb.WriteString("</table></div></div>\n")
	return sb.String()
}

func writeLockPairs(sb *strings.Builder, victim, sources *oct.Node, filteredVictim bool, opts Options) {
	const (
		pairSourceDepth = iota + 1
		pairVictimContextDepth
		pairSourceContextDepth
	)

	victimHash := lockPairHash(victim, victimDepth, opts)
	_, expandableVictim := victim.Agg().(*agg.TransactionCounter)
	var victimContext *oct.Node
	var groupOpen bool
	var filter [pairSourceContextDepth + 1]lockFilterLevel
	sources.Walk(func(node *oct.Node, depth int) {
		count := node.Agg().Score()
		filtered := filteredVictim
		if depth > 0 {
			filtered = filter[depth-1].filterChild(count)
		}
		filter[depth] = lockFilterLevel{target: count - count/5, filtered: filtered}
		if groupOpen && depth <= pairVictimContextDepth {
			sb.WriteString("</tbody>\n")
			groupOpen = false
		}

		switch depth {
		case pairSourceDepth:
			writeLockGroupStart(sb, filtered)
			sb.WriteString(`<tr class="oct-deadlock-region oct-ttimeout-pair">`)
			writeLockValue(sb, victim.Key(), victimHash, expandableVictim, false, nil)
			writeLockPairSource(sb, node, sourceDepth, opts)
			writeLockCount(sb, count)
			sb.WriteString("</tr></tbody>\n")
		case pairVictimContextDepth:
			victimContext = node
		case pairSourceContextDepth:
			if !groupOpen {
				writeLockGroupStart(sb, filter[pairVictimContextDepth].filtered)
			}
			sb.WriteString(`<tr class="oct-ttimeout-context"`)
			writeLockFilterAttribute(sb, filtered)
			sb.WriteString(">")
			if !groupOpen {
				writeLockValue(sb, victimContext.Key(), lockPairHash(victimContext, victimContextDepth, opts), true, true, nil)
				groupOpen = true
			}
			writeLockPairSource(sb, node, sourceContextDepth, opts)
			writeLockCount(sb, count)
			sb.WriteString("</tr>\n")
		}
	})
	if groupOpen {
		sb.WriteString("</tbody>\n")
	}
}

func writeLockPairSource(sb *strings.Builder, node *oct.Node, depth int, opts Options) {
	hash := lockPairHash(node, depth, opts)
	average := transactionAverage(node)
	var averageCell *string
	if average != "" {
		averageCell = &average
		if node.Key() == store.NoBlockingSource {
			hash = ""
			average = ""
		}
	}
	writeLockValue(sb, node.Key(), hash, depth == sourceContextDepth, false, averageCell)
}

func transactionAverage(node *oct.Node) string {
	if counter, ok := node.Agg().(*agg.TransactionCounter); ok {
		return counter.AverageSeconds()
	}
	return ""
}

func lockPairHash(node *oct.Node, depth int, opts Options) string {
	if depth >= opts.HashLevel {
		return node.Hash()
	}
	return ""
}
