package htmltable

import (
	"strings"

	oct "github.com/sdf1979/onectech-common"
	agg "github.com/sdf1979/onectech-common/aggregator"
)

const (
	timeoutProcessDepth = iota + 1
	timeoutVictimRegionsDepth
	timeoutVictimContextDepth
	timeoutSourceRegionsDepth
	timeoutSourceContextDepth
)

// RenderTtimeout группирует таймауты по парам пространств и типов блокировок.
// Внутри пары контекст жертвы и его хеш объединяются по строкам источников.
// Из opts используется порог HashLevel для уровней исходного дерева.
func RenderTtimeout(root *oct.Node, opts Options) string {
	if root == nil || root.Agg().Score() == 0 {
		return "<p>Нет данных о таймаутах.</p>\n"
	}

	var sb strings.Builder
	writeLockTableStart(&sb)
	sb.WriteString("<tbody>\n")
	writeLockSummaryRow(&sb, "Итого", root.Agg().Score())
	sb.WriteString("</tbody>\n")

	var victimRegions, sources *oct.Node
	var victimContext, sourceRegions string
	var filter [timeoutVictimRegionsDepth + 1]lockFilterLevel
	root.Walk(func(node *oct.Node, depth int) {
		count := node.Agg().Score()
		if depth <= timeoutVictimRegionsDepth {
			if victimRegions != nil {
				writeTimeoutRegionPairs(&sb, victimRegions, sources, filter[timeoutVictimRegionsDepth].filtered, opts)
				victimRegions = nil
			}
			filtered := depth > 0 && filter[depth-1].filterChild(count)
			filter[depth] = lockFilterLevel{target: count - count/5, filtered: filtered}
		}

		switch depth {
		case timeoutProcessDepth:
			writeLockGroupStart(&sb, filter[depth].filtered)
			writeLockSummaryRow(&sb, "Информационная база: "+node.Key(), count)
			sb.WriteString("</tbody>\n")
		case timeoutVictimRegionsDepth:
			victimRegions = node
			// Перегруппируем данные одного пространства жертвы по пространству источника.
			sources = oct.NewNode(&agg.Counter{})
		case timeoutVictimContextDepth:
			victimContext = node.Key()
		case timeoutSourceRegionsDepth:
			sourceRegions = node.Key()
		case timeoutSourceContextDepth:
			sources.Insert([]string{sourceRegions, victimContext, node.Key()}, agg.UpdateContext{Count: count})
		}
	})
	if victimRegions != nil {
		writeTimeoutRegionPairs(&sb, victimRegions, sources, filter[timeoutVictimRegionsDepth].filtered, opts)
	}
	sb.WriteString("</table></div></div>\n")
	return sb.String()
}

func writeTimeoutRegionPairs(sb *strings.Builder, victimRegions, sources *oct.Node, filteredRegions bool, opts Options) {
	const (
		sourceRegionsDepth = iota + 1
		victimContextDepth
		sourceContextDepth
	)

	victimRegionsHash := timeoutHash(victimRegions, timeoutVictimRegionsDepth, opts)
	var victimContext *oct.Node
	var groupOpen bool
	var filter [sourceContextDepth + 1]lockFilterLevel
	sources.Walk(func(node *oct.Node, depth int) {
		count := node.Agg().Score()
		filtered := filteredRegions
		if depth > 0 {
			filtered = filter[depth-1].filterChild(count)
		}
		filter[depth] = lockFilterLevel{target: count - count/5, filtered: filtered}
		if groupOpen && depth <= victimContextDepth {
			sb.WriteString("</tbody>\n")
			groupOpen = false
		}

		switch depth {
		case sourceRegionsDepth:
			writeLockGroupStart(sb, filtered)
			sb.WriteString(`<tr class="oct-deadlock-region oct-ttimeout-pair">`)
			writeLockValue(sb, victimRegions.Key(), victimRegionsHash, false, false)
			writeLockValue(sb, node.Key(), timeoutHash(node, timeoutSourceRegionsDepth, opts), false, false)
			writeLockCount(sb, count)
			sb.WriteString("</tr></tbody>\n")
		case victimContextDepth:
			victimContext = node
		case sourceContextDepth:
			if !groupOpen {
				writeLockGroupStart(sb, filter[victimContextDepth].filtered)
			}
			sb.WriteString(`<tr class="oct-ttimeout-context"`)
			writeLockFilterAttribute(sb, filtered)
			sb.WriteString(">")
			if !groupOpen {
				writeLockValue(sb, victimContext.Key(), timeoutHash(victimContext, timeoutVictimContextDepth, opts), true, true)
				groupOpen = true
			}
			writeLockValue(sb, node.Key(), timeoutHash(node, timeoutSourceContextDepth, opts), true, false)
			writeLockCount(sb, count)
			sb.WriteString("</tr>\n")
		}
	})
	if groupOpen {
		sb.WriteString("</tbody>\n")
	}
}

func timeoutHash(node *oct.Node, depth int, opts Options) string {
	if depth >= opts.HashLevel {
		return node.Hash()
	}
	return ""
}
