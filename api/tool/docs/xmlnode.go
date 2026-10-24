// xmlnode.go 通用 XML 树。
//
// docx/xlsx 都是「zip 里塞一堆 XML」，而且段落/表格/样式嵌套很深。逐层定义结构体
// 又长又容易漏字段（OOXML 的扩展点极多），而只读预览只关心少数几个元素，
// 所以用一个递归的通用树：按局部名找子节点，找得到的就渲染，找不到的自然忽略。
package docs

import (
	"encoding/xml"
	"io"
	"strings"
)

// xnode 通用 XML 节点（保留属性、直接文本与子节点）。
// 注意 Text 只收**直接**字符数据：docx 里文本都在叶子 <w:t> 上，正是我们需要的。
type xnode struct {
	XMLName xml.Name
	Attrs   []xml.Attr `xml:",any,attr"`
	Nodes   []xnode    `xml:",any"`
	Text    string     `xml:",chardata"`
}

func parseXMLTree(r io.Reader) (*xnode, error) {
	var root xnode
	if err := xml.NewDecoder(r).Decode(&root); err != nil {
		return nil, err
	}
	return &root, nil
}

// local 比较局部名：OOXML 里同名字段可能带不同命名空间前缀，按前缀比会漏。
func local(n xml.Name) string { return n.Local }

// child 取第一个同名子节点，没有返回 nil（调用方可以链式安全访问）。
func (n *xnode) child(name string) *xnode {
	if n == nil {
		return nil
	}
	for i := range n.Nodes {
		if local(n.Nodes[i].XMLName) == name {
			return &n.Nodes[i]
		}
	}
	return nil
}

// children 取全部同名子节点。
func (n *xnode) children(name string) []xnode {
	if n == nil {
		return nil
	}
	out := make([]xnode, 0, 4)
	for i := range n.Nodes {
		if local(n.Nodes[i].XMLName) == name {
			out = append(out, n.Nodes[i])
		}
	}
	return out
}

// attr 取属性值（按局部名，忽略命名空间）。
func (n *xnode) attr(name string) string {
	if n == nil {
		return ""
	}
	for _, a := range n.Attrs {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// val 取 <w:xxx w:val="…"> 这种包装元素的 val。
func (n *xnode) val() string { return n.attr("val") }

// findFirst 深度优先找第一个同名后代（图片的 blip、表格的 gridSpan 都用得上）。
func (n *xnode) findFirst(name string) *xnode {
	if n == nil {
		return nil
	}
	for i := range n.Nodes {
		if local(n.Nodes[i].XMLName) == name {
			return &n.Nodes[i]
		}
		if got := n.Nodes[i].findFirst(name); got != nil {
			return got
		}
	}
	return nil
}

// allText 收集节点下所有叶子文本（表格单元格取纯文本用）。
func (n *xnode) allText() string {
	if n == nil {
		return ""
	}
	var b strings.Builder
	var walk func(*xnode)
	walk = func(x *xnode) {
		for i := range x.Nodes {
			c := &x.Nodes[i]
			if len(c.Nodes) == 0 {
				b.WriteString(c.Text)
			}
			walk(c)
		}
	}
	walk(n)
	return b.String()
}
