package onectechcommon

import (
	"fmt"
	"html"
	"strings"
)

type HTMLBuilder struct {
	sb strings.Builder
}

func NewHTMLBuilder() *HTMLBuilder {
	return &HTMLBuilder{}
}

func (h *HTMLBuilder) WriteLogo(text string, logo string, telefon string, site string) {
	h.sb.WriteString(`<div style="display: flex; align-items: center; width: 100%;">`)

	if text != "" {
		h.sb.WriteString(`<span style="font-size: 30px; font-weight: bold; color: #006B9E;">`)
		h.sb.WriteString(text)
		h.sb.WriteString(`</span>`)
	}

	h.sb.WriteString(`<span style="margin-left: auto; display: flex; flex-direction: column; align-items: flex-end;">`)
	h.sb.WriteString(logo)

	if site != "" {
		href := site
		if !strings.HasPrefix(href, "http://") && !strings.HasPrefix(href, "https://") {
			href = "https://" + href
		}
		h.sb.WriteString(`<a href="`)
		h.sb.WriteString(href)
		h.sb.WriteString(`" style="margin-top: 8px; font-size: 14px; color: #006B9E; text-decoration: none;">`)
		h.sb.WriteString(site)
		h.sb.WriteString(`</a>`)
	}

	if telefon != "" {
		h.sb.WriteString(`<span style="margin-top: 8px; font-size: 14px; color: #39434d;">`)
		h.sb.WriteString(telefon)
		h.sb.WriteString(`</span>`)
	}

	h.sb.WriteString(`</span>`)

	h.sb.WriteString(`</div>`)
}

func (h *HTMLBuilder) WriteHeader(title string) {
	h.sb.WriteString(`<!DOCTYPE html>
<html lang="ru">
<head>
    <meta charset="UTF-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0">
    <title>`)
	h.sb.WriteString(title)
	h.sb.WriteString(`</title>
    <style>
        body {
            font-family: "Segoe UI", Arial, sans-serif;
            color: #39434d;
            margin: 20px;
            padding: 0;
        }
        h1, h2, h3, h4 {
            color: #006B9E;
        }
    </style>
</head>
<body>
`)
}

func (h *HTMLBuilder) WriteBodyTitleH1(headerText string) {
	fmt.Fprintf(&h.sb, "<h1>%s</h1>\n", headerText)
}

func (h *HTMLBuilder) WriteBodyTitleH2(headerText string) {
	fmt.Fprintf(&h.sb, "<h2>%s</h2>\n", headerText)
}

func (h *HTMLBuilder) WriteBodyTitleH3(headerText string) {
	fmt.Fprintf(&h.sb, "<h3>%s</h3>\n", headerText)
}

func (h *HTMLBuilder) WriteBodyTitleH4(headerText string) {
	fmt.Fprintf(&h.sb, "<h4>%s</h4>\n", headerText)
}

func (h *HTMLBuilder) WriteContent(content string) {
	h.sb.WriteString(content)
}

// ReportSection связывает заголовок раздела с готовой HTML-таблицей.
type ReportSection struct {
	Title   string
	Content string
}

// WriteReportSections выводит панель выбора и все разделы отчёта.
func (h *HTMLBuilder) WriteReportSections(sections ...ReportSection) {
	h.sb.WriteString(`<style>
.oct-section-picker {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
    margin: 12px 0 16px;
}
.oct-section-picker button {
    font: inherit;
    font-size: 14px;
    font-weight: 600;
    color: #006B9E;
    background: #edf4f8;
    border: 1px solid #c6dce8;
    border-radius: 7px;
    padding: 8px 12px;
    cursor: pointer;
}
.oct-section-picker button:hover { background: #dceef7; }
.oct-section-picker button[aria-pressed="true"] {
    background: #006B9E;
    border-color: #006B9E;
    color: #fff;
}
.oct-section-picker button:focus-visible {
    outline: 2px solid #006B9E;
    outline-offset: 2px;
}
</style>
<div class="oct-report-sections">
<nav class="oct-section-picker" aria-label="Разделы отчёта">
<button type="button" data-section="all" aria-pressed="true">Все</button>
`)
	for i, section := range sections {
		fmt.Fprintf(&h.sb, `<button type="button" data-section="%d" aria-pressed="false">%s</button>`, i, html.EscapeString(section.Title))
	}
	h.sb.WriteString("</nav>\n")
	for i, section := range sections {
		fmt.Fprintf(&h.sb, `<section data-report-section="%d">`, i)
		h.WriteBodyTitleH2(html.EscapeString(section.Title))
		h.WriteContent(section.Content)
		h.sb.WriteString("</section>\n")
	}
	h.sb.WriteString(`<script>
(function () {
    const report = document.currentScript.parentElement;
    const buttons = report.querySelectorAll(".oct-section-picker button");
    const sections = report.querySelectorAll("section[data-report-section]");

    buttons.forEach(function (button) {
        button.addEventListener("click", function () {
            const id = button.dataset.section;
            buttons.forEach(function (item) {
                item.setAttribute("aria-pressed", String(item === button));
            });
            sections.forEach(function (section) {
                section.hidden = id !== "all" && section.dataset.reportSection !== id;
            });
        });
    });
})();
</script>
</div>
`)
}

// WriteContentTtimeout добавляет раздел с готовой таблицей таймаутов.
func (h *HTMLBuilder) WriteContentTtimeout(content string) {
	h.sb.WriteString(`<section class="oct-ttimeout">`)
	h.WriteBodyTitleH2("Таймауты на управляемых блокировках")
	h.WriteContent(content)
	h.sb.WriteString("</section>\n")
}

func (h *HTMLBuilder) WriteFooter() {
	h.sb.WriteString("\n</body>\n</html>")
}

func (h *HTMLBuilder) String() string {
	return h.sb.String()
}
