package onectechcommon

import (
	"sort"

	agg "github.com/sdf1979/onectech-common/aggregator"
)

// Node — узел дерева агрегации. Каждый узел хранит свой ключ
// (строку, под которой он лежит в children родителя), агрегатор
// и карту детей. Корень дерева имеет key == "".
type Node struct {
	key             string
	children        map[string]*Node
	remainder       *Node
	isRemainder     bool
	limitedChildren bool
	levelOrder      int
	agg             agg.Aggregator
}

// NewNode создаёт корневой узел с заданным агрегатором.
func NewNode(a agg.Aggregator) *Node {
	return &Node{
		children: make(map[string]*Node),
		agg:      a,
	}
}

// Insert добавляет путь в дерево, применяя ctx к агрегатору
// на каждом уровне. Отсутствующие узлы создаются на лету,
// их агрегаторы клонируются от родителя.
func (n *Node) Insert(path []string, ctx agg.UpdateContext) {
	n.insertPath(path, ctx)
}

func (n *Node) insertPath(path []string, ctx agg.UpdateContext) *Node {
	current := n
	for _, key := range path {
		current.agg.Apply(ctx)
		current = current.child(key)
	}
	current.agg.Apply(ctx)
	return current
}

func (n *Node) child(key string) *Node {
	child, ok := n.children[key]
	if !ok {
		child = NewNode(n.agg.Clone())
		child.key = key
		n.children[key] = child
	}
	return child
}

var exceptionLevelOrder = map[string]int{
	"ERROR": 1, "WARNING": 2, "INFO": 3, "DEBUG": 4, "TRACE": 5,
}

func (n *Node) insertException(path []string, context, descr string, ctx agg.UpdateContext, remainder bool) {
	parent := n.insertPath(path, ctx)
	if len(path) == 3 {
		n.children[path[0]].children[path[1]].levelOrder = exceptionLevelOrder[path[1]]
	}
	if context != "" {
		parent = parent.child(context)
		parent.agg.Apply(ctx)
	}
	parent.limitedChildren = true
	if !remainder {
		parent.child(descr).agg.Apply(ctx)
		return
	}
	// Значение Descr может буквально совпадать с подписью итоговой строки.
	if parent.remainder == nil {
		parent.remainder = NewNode(parent.agg.Clone())
		parent.remainder.key = descr
		parent.remainder.isRemainder = true
	}
	parent.remainder.agg.Apply(ctx)
}

// Calculate пересчитывает агрегаторы всего дерева сверху вниз.
func (n *Node) Calculate() {
	n.calculateRecursive(nil)
}

func (n *Node) calculateRecursive(parent *Node) {
	var parentAgg agg.Aggregator
	if parent != nil {
		parentAgg = parent.agg
	}
	n.agg.Calculate(parentAgg)
	for _, c := range n.children {
		c.calculateRecursive(n)
	}
	if n.remainder != nil {
		n.remainder.calculateRecursive(n)
	}
}

// Key возвращает ключ узла — строку, под которой он лежит
// в children родителя. Для корня возвращает "".
func (n *Node) Key() string { return n.key }

// Agg даёт доступ к агрегатору узла.
func (n *Node) Agg() agg.Aggregator { return n.agg }

// HasChildren сообщает, есть ли у узла дочерние элементы.
func (n *Node) HasChildren() bool { return len(n.children) > 0 || n.remainder != nil }

// IsRemainder сообщает, что строка суммирует остальные значения группы.
func (n *Node) IsRemainder() bool { return n.isRemainder }

// HasLimitedChildren сообщает, что выборка дочерних строк уже ограничена при анализе.
func (n *Node) HasLimitedChildren() bool { return n.limitedChildren }

// LevelOrder задаёт порядок уровней EXCP. Для остальных узлов возвращает 0.
func (n *Node) LevelOrder() int { return n.levelOrder }

// Hash возвращает Base64-представление xxhash от ключа узла.
// Для корня (key == "") возвращает "" — корень не имеет
// собственного ключа, и хешировать нечего.
func (n *Node) Hash() string {
	if n.key == "" {
		return ""
	}
	return HashOf(n.key).String()
}

// Walk обходит дерево в pre-order: сначала узел, затем дети
// в порядке убывания Score (см. sortedChildren) и в конце строку «Прочее».
// Порядок обхода — часть контракта: на него опирается htmltable,
// который строит строки таблицы в порядке вызова.
func (n *Node) Walk(fn func(node *Node, depth int)) {
	var rec func(node *Node, depth int)
	rec = func(node *Node, depth int) {
		fn(node, depth)
		for _, k := range sortedChildren(node.children) {
			rec(node.children[k], depth+1)
		}
		if node.remainder != nil {
			rec(node.remainder, depth+1)
		}
	}
	rec(n, 0)
}

// Уровни EXCP упорядочены по значимости, остальные узлы — по убыванию Score.
func sortedChildren(m map[string]*Node) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if m[keys[i]].levelOrder != m[keys[j]].levelOrder {
			return m[keys[i]].levelOrder < m[keys[j]].levelOrder
		}
		if m[keys[i]].agg.Score() != m[keys[j]].agg.Score() {
			return m[keys[i]].agg.Score() > m[keys[j]].agg.Score()
		}
		return keys[i] < keys[j]
	})
	return keys
}
