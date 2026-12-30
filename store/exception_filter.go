package store

// excludedReportExceptions скрывает указанные типы EXCP в обоих отчётах.
// События сохраняются в базе и участвуют в сопоставлении с Context.
var excludedReportExceptions = []string{
	"e5ea5707-4c6d-4264-ba53-fa399bb576fa", // Дублирует сведения об управляемой взаимоблокировке.
}
