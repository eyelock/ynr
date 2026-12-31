package query

import (
	"fmt"
	"regexp"
	"strings"
)

// The label grammar of ADR-006 rule 10: a key and a value a user chose, never content.
var (
	labelKey   = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,31}$`)
	labelValue = regexp.MustCompile(`^[A-Za-z0-9._/#-]{1,64}$`)
)

// CheckLabel checks one --label argument, written key:value.
func CheckLabel(l string) error {
	k, v, ok := strings.Cut(l, ":")
	if !ok {
		return fmt.Errorf("--label %q: write it key:value", l)
	}
	if !labelKey.MatchString(k) {
		return fmt.Errorf("--label %q: a key starts with a lower-case letter and holds up to 32 of a-z, 0-9, _, . and -", l)
	}
	if !labelValue.MatchString(v) || strings.HasPrefix(v, "/") {
		return fmt.Errorf("--label %q: a value is 1 to 64 of A-Z, a-z, 0-9, . _ / # and -, and does not start with /", l)
	}
	return nil
}

// labelValueCap is the most distinct values of one label key an answer names; the rest read as
// LabelOther. It is the cap ynh's registry declares for ynh.label (ynr.cardinality), which ynh
// does not enforce (its telemetry spec 5.3.3).
const labelValueCap = 100

// LabelOther is what a label value past the cap reads as. No label can hold it: the grammar has
// no parentheses.
const LabelOther = "(other)"

// sessionLabels is the CTE that gives each session its run labels, from ynh's own records of it:
// its ynh.session or ynh.run span, or, while it runs, its ynh.session.started event. A vendor's
// records join them by ynh.session.id: ynh does not promise labels on those records (telemetry
// spec 7.6). Its columns are named apart so a query can join it beside any view.
const sessionLabels = `session_labels AS (
  SELECT label_sid, any_value(labels) AS joined_labels FROM (
    SELECT session_id AS label_sid, labels FROM spans WHERE name IN ('ynh.session', 'ynh.run') AND time < $until
    UNION ALL
    SELECT session_id, labels FROM logs WHERE event = 'ynh.session.started' AND time < $until
  ) WHERE label_sid IS NOT NULL AND cardinality(labels) > 0
  GROUP BY label_sid
)`

// joinLabels joins session_labels to a view's rows, and labelsJoined is --label over the join: the
// session's labels, else the record's own when no record of ynh's in the hours read names any.
const (
	joinLabels   = `LEFT JOIN session_labels ON label_sid = session_id`
	labelsJoined = `labels_match(coalesce(joined_labels, labels), $labels)`
)

// LabelsParam joins labels into the text the queries' labels_match takes: empty for no filter.
func LabelsParam(labels []string) string { return strings.Join(labels, "\x1f") }
