package htmltable

import (
	"fmt"
	"html"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"

	oct "github.com/sdf1979/onectech-common"
	agg "github.com/sdf1979/onectech-common/aggregator"
)

// renderSeq обеспечивает уникальные id флажков фильтрации на странице.
var renderSeq uint64

// Options — параметры рендера HTML-таблицы.
type Options struct {
	FirstColumn string // заголовок первой колонки, обычно "Итого:"
	SortColumn  string // колонка стартовой сортировки; "" → "Score"
	HashLevel   int    // с какого depth выводить хеш
}

// Render строит готовую HTML-таблицу из дерева агрегации.
// Никакого JSON и JS-рендера: JS только сортирует готовые <tr>.
//
// Колонка "Хеш" выводится, начиная с глубины opts.HashLevel.
// Хеш берётся у самого узла (Node.Hash), htmltable не знает,
// каким алгоритмом он получен.
func Render(root *oct.Node, opts Options) string {
	return render(root, opts, "")
}

// RenderExceptions выводит описания исключений и связанные с ними контексты.
func RenderExceptions(root *oct.Node, opts Options, withContext bool) string {
	layout := "descriptions"
	if withContext {
		layout = "contexts"
	}
	return render(root, opts, layout)
}

func render(root *oct.Node, opts Options, exceptionLayout string) string {
	headers, getters, scoreCol, sortDir := buildColumns(root.Agg(), opts)

	var sb strings.Builder
	sb.Grow(1 << 20) // стартовый буфер 1 МБ — не реаллоцируем постоянно

	sb.WriteString(`<style>`)
	sb.WriteString(tableCSS)
	sb.WriteString(`</style>`)

	var filterID string
	if root.HasChildren() {
		// Связь с таблицей — через id: table[data-filter] = input#id.
		seq := atomic.AddUint64(&renderSeq, 1)
		filterID = "oct-filter-" + strconv.FormatUint(seq, 10)
		sb.WriteString(`<div class="oct-controls">`)
		sb.WriteString(`<label class="oct-filter" for="`)
		sb.WriteString(filterID)
		sb.WriteString(`"><input type="checkbox" id="`)
		sb.WriteString(filterID)
		sb.WriteString(`" class="oct-filter-toggle" checked>`)
		sb.WriteString(`<span class="oct-filter-text">Ограничить выборку данных</span>`)
		sb.WriteString(`</label>`)
		sb.WriteString(`</div>`)
	}

	sb.WriteString(`<table class="oct-table"`)
	if exceptionLayout != "" {
		fmt.Fprintf(&sb, ` data-exceptions="%s"`, exceptionLayout)
	}
	if filterID != "" {
		fmt.Fprintf(&sb, ` data-filter="%s"`, filterID)
	}
	if scoreCol > 0 {
		fmt.Fprintf(&sb, ` data-sort-col="%d" data-sort-dir="%d"`, scoreCol, sortDir)
	}
	sb.WriteString(`><thead><tr>`)

	withContext := exceptionLayout == "contexts"
	writeHeaderRow(&sb, headers, scoreCol, sortDir, withContext)
	sb.WriteString(`</tr></thead><tbody>`)

	// Walk идёт pre-order, поэтому на момент отрисовки строки
	// глубины d строка-родитель (depth-1) уже отрисована.
	// Достаточно хранить id последней строки на каждой глубине.
	rowID := 0
	parentByDepth := make([]string, 0, 8)
	var groups map[descriptionKey]*descriptionGroup
	var context *oct.Node
	var exceptionID string

	root.Walk(func(node *oct.Node, depth int) {
		if withContext {
			switch {
			case node.HasLimitedChildren():
				context = node
				return
			case depth > 0 && !node.HasChildren():
				addDescription(groups, node, context)
				return
			}
			rowID = writeDescriptionGroups(&sb, groups, exceptionID, rowID, getters)
			groups = make(map[descriptionKey]*descriptionGroup)
		}
		// Хеш берём у самого узла — htmltable не знает,
		// что там xxhash и Base64.
		hashStr := ""
		if depth >= opts.HashLevel && !node.IsRemainder() {
			hashStr = node.Hash()
		}

		id := strconv.Itoa(rowID)
		rowID++

		parentID := ""
		if depth > 0 && depth <= len(parentByDepth) {
			parentID = parentByDepth[depth-1]
		}
		var kind string
		if exceptionLayout != "" {
			switch {
			case !node.HasChildren() && depth > 0:
				kind = "description"
			default:
				kind = "group"
			}
		}
		writeRow(&sb, id, parentID, depth, node, hashStr, getters, kind, withContext)
		exceptionID = id

		if depth < len(parentByDepth) {
			parentByDepth[depth] = id
		} else {
			parentByDepth = append(parentByDepth, id)
		}
	})
	writeDescriptionGroups(&sb, groups, exceptionID, rowID, getters)

	sb.WriteString(`</tbody></table>`)
	sb.WriteString(`<script>`)
	sb.WriteString(tableJS)
	sb.WriteString(`</script>`)
	return sb.String()
}

// Группы собираются только внутри одного типа исключения. Сохраняем количество
// для каждой пары описания и контекста, включая отдельную строку «Прочее».
type descriptionKey struct {
	text      string
	remainder bool
}

type descriptionGroup struct {
	description *oct.Node
	total       int64
	rows        []contextRow
}

type contextRow struct {
	context *oct.Node
	count   *oct.Node
}

func addDescription(groups map[descriptionKey]*descriptionGroup, descr, context *oct.Node) {
	key := descriptionKey{text: descr.Key(), remainder: descr.IsRemainder()}
	group := groups[key]
	if group == nil {
		group = &descriptionGroup{description: descr}
		groups[key] = group
	}
	group.total += descr.Agg().Score()
	group.rows = append(group.rows, contextRow{context: context, count: descr})
}

func writeDescriptionGroups(sb *strings.Builder, groups map[descriptionKey]*descriptionGroup, parentID string, rowID int, getters []func(agg.Aggregator) string) int {
	ordered := make([]*descriptionGroup, 0, len(groups))
	for _, group := range groups {
		ordered = append(ordered, group)
	}
	sort.Slice(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if a.description.IsRemainder() != b.description.IsRemainder() {
			return !a.description.IsRemainder()
		}
		if a.total != b.total {
			return a.total > b.total
		}
		return a.description.Key() < b.description.Key()
	})
	for _, group := range ordered {
		sort.SliceStable(group.rows, func(i, j int) bool {
			return group.rows[i].count.Agg().Score() > group.rows[j].count.Agg().Score()
		})
		for i, row := range group.rows {
			if i == 0 {
				fmt.Fprintf(sb, `<tr data-id="%d" data-parent="%s" data-kind="description" data-total="%d"`, rowID, parentID, group.total)
				if group.description.IsRemainder() {
					sb.WriteString(` data-remainder="true"`)
				}
				fmt.Fprintf(sb, `><td class="oct-td-key" rowspan="%d">`, len(group.rows))
				writeExceptionText(sb, group.description.Key(), false)
				sb.WriteString(`</td>`)
				rowID++
			} else {
				sb.WriteString(`<tr data-kind="context">`)
			}
			sb.WriteString(`<td class="oct-context">`)
			writeExceptionText(sb, row.context.Key(), true)
			sb.WriteString(`</td>`)
			writeValues(sb, row.count, row.context.Hash(), getters)
		}
	}
	return rowID
}

// buildColumns инспектирует тип агрегатора и возвращает:
// заголовки, геттеры значений, индекс колонки Score и направление сортировки.
func buildColumns(a agg.Aggregator, opts Options) (
	headers []string,
	getters []func(agg.Aggregator) string,
	scoreCol int,
	sortDir int,
) {
	scoreCol = -1
	sortDir = -1

	aggType := reflect.TypeOf(a)
	if aggType.Kind() == reflect.Pointer {
		aggType = aggType.Elem()
	}

	if aggType.Kind() != reflect.Struct {
		// Не-структура: колонка "Хеш" + "Score".
		headers = []string{opts.FirstColumn, "Хеш", "Score"}
		getters = []func(agg.Aggregator) string{
			func(a agg.Aggregator) string { return strconv.Itoa(int(a.Score())) },
		}
		return headers, getters, 2, -1
	}

	headers = []string{opts.FirstColumn, "Хеш"}
	headerIdx := 2

	for i := 0; i < aggType.NumField(); i++ {
		f := aggType.Field(i)
		if f.PkgPath != "" {
			continue
		}
		col := f.Name
		if tag, ok := f.Tag.Lookup("json"); ok {
			parts := strings.Split(tag, ",")
			if parts[0] == "-" {
				continue
			}
			if parts[0] != "" {
				col = parts[0]
			}
		}
		headers = append(headers, col)

		if isScoreField(f.Name, col, opts.SortColumn) {
			scoreCol = headerIdx
		}
		headerIdx++

		idx := i
		getters = append(getters, func(a agg.Aggregator) string {
			v := reflect.ValueOf(a)
			if v.Kind() == reflect.Pointer {
				v = v.Elem()
			}
			return fmt.Sprintf("%v", v.Field(idx).Interface())
		})
	}
	return headers, getters, scoreCol, sortDir
}

// isScoreField: приоритет — явно заданное имя > имя поля "Score" > json-тег "score".
func isScoreField(fieldName, col, sortColumnName string) bool {
	switch {
	case sortColumnName != "":
		return col == sortColumnName || fieldName == sortColumnName
	case fieldName == "Score" || strings.EqualFold(col, "score"):
		return true
	}
	return false
}

// writeHeaderRow рендерит <thead><tr>. Первые две колонки (ключ и хеш)
// не сортируемые. Для стрелки резервируется место в каждом сортируемом
// заголовке, но видна она только у выбранной колонки.
func writeHeaderRow(sb *strings.Builder, headers []string, scoreCol, sortDir int, withContext bool) {
	for i, h := range headers {
		if i == 1 && withContext {
			sb.WriteString(`<th class="oct-th">Контекст</th>`)
		}
		if i == 0 || i == 1 {
			sb.WriteString(`<th class="oct-th">`)
			sb.WriteString(html.EscapeString(h))
			sb.WriteString(`</th>`)
			continue
		}
		sb.WriteString(`<th class="oct-th oct-sortable" data-col="`)
		sb.WriteString(strconv.Itoa(i))
		sb.WriteString(`">`)
		sb.WriteString(html.EscapeString(h))

		if i == scoreCol {
			sb.WriteString(`<span class="oct-arrow">`)
			if sortDir == 1 {
				sb.WriteString("▲")
			} else {
				sb.WriteString("▼")
			}
		} else {
			sb.WriteString(`<span class="oct-arrow oct-arrow-off">`)
		}
		sb.WriteString(`</span>`)

		sb.WriteString(`</th>`)
	}
}

// writeRow рендерит одну <tr>. hashStr приходит готовым —
// хеш посчитан на уровне Node, а не здесь.
func writeRow(
	sb *strings.Builder,
	id, parentID string,
	depth int,
	node *oct.Node,
	hashStr string,
	getters []func(agg.Aggregator) string,
	kind string,
	withContext bool,
) {
	rowClass := "oct-d0"
	if depth%2 != 0 {
		rowClass = "oct-d1"
	}
	sb.WriteString(`<tr class="`)
	sb.WriteString(rowClass)
	sb.WriteString(`" data-id="`)
	sb.WriteString(id)
	sb.WriteString(`" data-parent="`)
	sb.WriteString(parentID)
	sb.WriteString(`"`)
	if kind != "" {
		fmt.Fprintf(sb, ` data-kind="%s"`, kind)
	}
	if node.IsRemainder() {
		sb.WriteString(` data-remainder="true"`)
	}
	if order := node.LevelOrder(); order > 0 {
		fmt.Fprintf(sb, ` data-level-order="%d"`, order)
	}
	if node.HasLimitedChildren() {
		sb.WriteString(` data-limited-children="true"`)
	}
	sb.WriteString(`>`)

	// Первая колонка — ключ с отступом по глубине.
	sb.WriteString(`<td class="oct-td-key"`)
	if withContext {
		sb.WriteString(` colspan="2"`)
	}
	sb.WriteString(` style="padding-left:`)
	indent := depth * 20
	if kind != "" {
		indent = depth * 12
		if kind == "description" {
			indent -= 12
		}
	}
	sb.WriteString(strconv.Itoa(indent))
	sb.WriteString(`px">`)
	if depth == 0 {
		writeCell(sb, " Итого")
	} else if kind == "description" {
		writeExceptionText(sb, node.Key(), false)
	} else {
		writeCell(sb, node.Key())
	}
	sb.WriteString(`</td>`)
	writeValues(sb, node, hashStr, getters)
}

func writeValues(sb *strings.Builder, node *oct.Node, hashStr string, getters []func(agg.Aggregator) string) {
	// Вторая колонка — Хеш (Base64). Для строк выше hashLevel
	// hashStr == "", ячейка остаётся пустой.
	sb.WriteString(`<td class="oct-td oct-td-hash">`)
	sb.WriteString(html.EscapeString(hashStr))
	sb.WriteString(`</td>`)

	// Колонки агрегатора — data-k для клиентской сортировки.
	// oct-td-nw запрещает перенос строк в этих ячейках.
	for _, g := range getters {
		v := g(node.Agg())
		sb.WriteString(`<td class="oct-td oct-td-nw" data-k="`)
		sb.WriteString(html.EscapeString(numericKey(v)))
		sb.WriteString(`">`)
		writeCell(sb, v)
		sb.WriteString(`</td>`)
	}
	sb.WriteString(`</tr>`)
}
