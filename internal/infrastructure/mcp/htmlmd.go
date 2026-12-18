package mcp

import (
	"html"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// HTMLToMarkdown конвертирует HTML (в том числе формат хранения Confluence
// storage format) в Markdown. Поддержаны заголовки, абзацы, списки (в т.ч.
// вложенные), ссылки, выделение, код и блоки кода (макрос code), таблицы,
// горизонтальные линии. Остальные теги отбрасываются с сохранением текста;
// script и style удаляются целиком.
//
// Конвертер намеренно прост и не тянет внешних зависимостей; при росте
// требований его можно заменить библиотекой html-to-markdown, сохранив сигнатуру.
func HTMLToMarkdown(src string) string {
	c := &mdConv{}
	c.run(src)
	return tidy(c.out.String())
}

type listCtx struct {
	ordered bool
	n       int
}

type mdConv struct {
	out     strings.Builder
	lists   []listCtx
	pre     int      // глубина pre / блока кода
	skip    int      // глубина script/style
	hrefs   []string // стек ссылок
	rowTH   bool     // в строке таблицы были th
	rowCols int      // число ячеек строки
	rows    int      // номер строки в таблице
}

var (
	reTagName = regexp.MustCompile(`^/?([a-zA-Z][a-zA-Z0-9:_-]*)`)
	reHref    = regexp.MustCompile(`(?i)\bhref\s*=\s*("([^"]*)"|'([^']*)')`)
	reBlank   = regexp.MustCompile(`\n{3,}`)
)

func (c *mdConv) run(s string) {
	for len(s) > 0 {
		i := strings.IndexByte(s, '<')
		if i < 0 {
			c.text(s)
			return
		}
		c.text(s[:i])
		s = s[i:]
		switch {
		case strings.HasPrefix(s, "<![CDATA["):
			end := strings.Index(s, "]]>")
			if end < 0 {
				c.raw(s[len("<![CDATA["):])
				return
			}
			c.raw(s[len("<![CDATA["):end])
			s = s[end+3:]
		case strings.HasPrefix(s, "<!--"):
			end := strings.Index(s, "-->")
			if end < 0 {
				return
			}
			s = s[end+3:]
		default:
			end := strings.IndexByte(s, '>')
			if end < 0 { // «<» без закрытия — обычный текст
				c.text(s)
				return
			}
			c.tag(s[1:end])
			s = s[end+1:]
		}
	}
}

// raw выводит текст как есть (CDATA, содержимое pre).
func (c *mdConv) raw(s string) {
	if c.skip == 0 {
		c.out.WriteString(s)
	}
}

// text выводит текстовый узел: сущности раскрываются, пробелы схлопываются.
func (c *mdConv) text(s string) {
	if c.skip > 0 || s == "" {
		return
	}
	s = html.UnescapeString(s)
	if c.pre > 0 {
		c.out.WriteString(s)
		return
	}
	lead := unicode.IsSpace([]rune(s)[0])
	trail := unicode.IsSpace([]rune(s)[len([]rune(s))-1])
	s = strings.Join(strings.Fields(s), " ")
	cur := c.out.String()
	inline := cur != "" && !strings.HasSuffix(cur, "\n") && !strings.HasSuffix(cur, " ")
	if (lead || s == "") && inline {
		c.out.WriteByte(' ') // пробел между строчными элементами
	}
	c.out.WriteString(s)
	if trail && s != "" {
		c.out.WriteByte(' ')
	}
}

// blank гарантирует пустую строку перед блоком.
func (c *mdConv) blank() {
	cur := c.out.String()
	switch {
	case cur == "", strings.HasSuffix(cur, "\n\n"):
	case strings.HasSuffix(cur, "\n"):
		c.out.WriteByte('\n')
	default:
		c.out.WriteString("\n\n")
	}
}

// newline гарантирует начало новой строки.
func (c *mdConv) newline() {
	if cur := c.out.String(); cur != "" && !strings.HasSuffix(cur, "\n") {
		c.out.WriteByte('\n')
	}
}

func (c *mdConv) tag(raw string) {
	m := reTagName.FindStringSubmatch(raw)
	if m == nil {
		return
	}
	name := strings.ToLower(m[1])
	closing := strings.HasPrefix(raw, "/")

	if name == "script" || name == "style" {
		if closing {
			if c.skip > 0 {
				c.skip--
			}
		} else if !strings.HasSuffix(raw, "/") {
			c.skip++
		}
		return
	}
	if c.skip > 0 {
		return
	}

	switch name {
	case "h1", "h2", "h3", "h4", "h5", "h6":
		c.blank()
		if !closing {
			c.out.WriteString(strings.Repeat("#", int(name[1]-'0')) + " ")
		} else {
			c.out.WriteString("\n\n")
		}
	case "p", "div", "blockquote":
		c.blank()
	case "br":
		c.out.WriteString("\n")
	case "hr":
		c.blank()
		c.out.WriteString("---\n\n")
	case "ul", "ol":
		if closing {
			if n := len(c.lists); n > 0 {
				c.lists = c.lists[:n-1]
			}
			if len(c.lists) == 0 {
				c.blank()
			}
		} else {
			if len(c.lists) == 0 {
				c.blank()
			}
			c.lists = append(c.lists, listCtx{ordered: name == "ol"})
		}
	case "li":
		if closing {
			c.newline()
			return
		}
		c.newline()
		depth := len(c.lists) - 1
		if depth < 0 {
			c.out.WriteString("- ")
			return
		}
		c.out.WriteString(strings.Repeat("  ", depth))
		if c.lists[depth].ordered {
			c.lists[depth].n++
			c.out.WriteString(strconv.Itoa(c.lists[depth].n) + ". ")
		} else {
			c.out.WriteString("- ")
		}
	case "strong", "b":
		c.out.WriteString("**")
	case "em", "i":
		c.out.WriteString("*")
	case "code":
		if c.pre == 0 {
			c.out.WriteString("`")
		}
	case "pre":
		if !closing {
			c.blank()
		}
		if closing {
			if c.pre > 0 {
				c.pre--
			}
			c.newline()
			c.out.WriteString("```\n\n")
		} else {
			c.out.WriteString("```\n")
			c.pre++
		}
	case "ac:plain-text-body": // тело макроса code в Confluence
		if closing {
			if c.pre > 0 {
				c.pre--
			}
			c.newline()
			c.out.WriteString("```\n\n")
		} else {
			c.blank()
			c.out.WriteString("```\n")
			c.pre++
		}
	case "a":
		if closing {
			if n := len(c.hrefs); n > 0 {
				if href := c.hrefs[n-1]; href != "" {
					c.out.WriteString("](" + href + ")")
				}
				c.hrefs = c.hrefs[:n-1]
			}
			return
		}
		href := ""
		if h := reHref.FindStringSubmatch(raw); h != nil {
			href = html.UnescapeString(h[2] + h[3])
		}
		c.hrefs = append(c.hrefs, href)
		if href != "" {
			c.out.WriteString("[")
		}
	case "table":
		c.blank()
		c.rows = 0
	case "tr":
		if closing {
			c.out.WriteString("|\n")
			if c.rows == 0 && c.rowTH {
				c.out.WriteString("|" + strings.Repeat(" --- |", c.rowCols) + "\n")
			}
			c.rows++
			return
		}
		c.newline()
		c.rowTH, c.rowCols = false, 0
	case "th", "td":
		if closing {
			c.out.WriteString(" ")
			return
		}
		c.rowCols++
		if name == "th" {
			c.rowTH = true
		}
		c.out.WriteString("| ")
	}
}

// tidy убирает хвостовые пробелы и лишние пустые строки.
func tidy(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.TrimSpace(reBlank.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}
