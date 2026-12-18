package domain

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestExternalRefOf(t *testing.T) {
	cases := []struct {
		name string
		md   map[string]string
		ok   bool
		want ExternalRef
	}{
		{"нет полей", map[string]string{"author": "x"}, false, ExternalRef{}},
		{"nil", nil, false, ExternalRef{}},
		{"Jira по ключу", map[string]string{"external_id": " WP-42 "}, true, ExternalRef{System: "jira", ID: "WP-42"}},
		{"Confluence по числу", map[string]string{"external_id": "12345"}, true, ExternalRef{System: "confluence", ID: "12345"}},
		{"Confluence по ссылке", map[string]string{"external_id": "x1", "external_url": "https://c.atlassian.net/wiki/spaces/E/pages/1"}, true,
			ExternalRef{System: "confluence", ID: "x1", URL: "https://c.atlassian.net/wiki/spaces/E/pages/1"}},
		{"Jira по ссылке", map[string]string{"external_url": "https://c.atlassian.net/browse/WP-1"}, true,
			ExternalRef{System: "jira", URL: "https://c.atlassian.net/browse/WP-1"}},
		{"явная система", map[string]string{"external_id": "12345", "external_system": "JIRA"}, true, ExternalRef{System: "jira", ID: "12345"}},
		{"не определить", map[string]string{"external_id": "abc"}, true, ExternalRef{ID: "abc"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ExternalRefOf(tc.md)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}
