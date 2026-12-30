package store

import (
	"database/sql"
	"regexp"
	"strings"
)

type exceptionDescriptionRule struct {
	contains    string
	replaceWith string
	lines       []descriptionLine
}

type descriptionLine struct {
	patterns []*regexp.Regexp
	format   string
	required bool
}

const scheduledJobUnavailable = "Регламентное задание недоступно по функциональным опциям"
const searcherError = "Сервер sm-searcher вернул ошибку (500)"

var (
	searcherAddress = regexp.MustCompile(`при обращении к адресу:[ \t]*\(?(?P<address>https?://[^/\s()?#]+)`)
	searcherCause   = regexp.MustCompile(`(?m)^Cause:[ \t]*\r?\n[ \t]*(?P<detail>[^\r\n]+)`)
	searcherDetail  = regexp.MustCompile(`детали ошибки:[ \t]*(?P<detail>[^\r\n]+)`)
)

// Для каждого Exception применяется первое совпавшее правило.
var exceptionDescriptionRules = map[string][]exceptionDescriptionRule{
	"afd2b550-0d52-4e03-b448-15ed68d87ac5": {
		{
			contains:    "Данные были изменены или удалены другим пользователем",
			replaceWith: "Данные были изменены или удалены другим пользователем",
		},
		{
			contains:    "Недостаточно прав для просмотра",
			replaceWith: "Недостаточно прав для просмотра",
		},
	},
	"8d366056-4d5a-4d88-a207-0ae535b7d28e": {
		{
			contains: scheduledJobUnavailable,
			replaceWith: scheduledJobUnavailable + "\n" +
				"или не поддерживает работу в текущем режиме работы программы.\n" +
				"Выполнение прервано.",
			lines: []descriptionLine{
				{
					patterns: []*regexp.Regexp{
						regexp.MustCompile(`(?P<job>Метаданные\.РегламентныеЗадания\.[\p{L}_][\p{L}\p{N}_]*)`),
					},
					format: "${job}",
				},
			},
		},
	},
	"90493d22-d848-491b-82b3-12b37810ca27": {
		{
			contains:    searcherError,
			replaceWith: "Ошибка полнотекстового поиска. " + searcherError + ".",
			lines: []descriptionLine{
				{
					patterns: []*regexp.Regexp{searcherAddress},
					format:   "Адрес: ${address}",
				},
				{
					patterns: []*regexp.Regexp{searcherCause, searcherDetail},
					format:   "Детали ошибки: ${detail}",
					required: true,
				},
			},
		},
	},
}

func normalizedDescription(exception, descr string) sql.NullString {
	for _, rule := range exceptionDescriptionRules[exception] {
		if !strings.Contains(descr, rule.contains) {
			continue
		}
		if len(rule.lines) == 0 {
			return sql.NullString{String: rule.replaceWith, Valid: true}
		}
		var result strings.Builder
		result.WriteString(rule.replaceWith)
		for _, line := range rule.lines {
			text := line.extract(descr)
			if text == "" {
				if line.required {
					return sql.NullString{}
				}
				continue
			}
			result.WriteByte('\n')
			result.WriteString(text)
		}
		return sql.NullString{String: result.String(), Valid: true}
	}
	return sql.NullString{}
}

func (line descriptionLine) extract(descr string) string {
	for _, pattern := range line.patterns {
		if match := pattern.FindStringSubmatchIndex(descr); match != nil {
			return string(pattern.ExpandString(nil, line.format, descr, match))
		}
	}
	return ""
}
