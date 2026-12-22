package ui

import (
	"strings"
	"testing"
)

func TestRequestHistoryDashboardControlsAndStates(t *testing.T) {
	html, err := Static.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		`id="requestSearch"`,
		`id="requestStatus"`,
		`id="requestCache"`,
		`id="requestProvider"`,
		`Provider (exact)`,
		`<option>BAD_REQUEST</option>`,
		`<option>NOT_FOUND</option>`,
		`<option>SERVICE_UNAVAILABLE</option>`,
		`<th>Provider</th>`,
		`id="clearRequestFilters"`,
		`id="previousRequests"`,
		`id="nextRequests"`,
		`requestPageData.has_more && requestPageData.next_cursor`,
		`requestCursorStack.push(String(requestPageData.next_cursor))`,
		`requestPageIndex--`,
		`requestPageIndex++`,
		`Loading requests...`,
		`No requests yet.`,
		`No requests match these filters.`,
		`escapeHtml(r.created_at)`,
		`new URLSearchParams({limit:'25'})`,
		`params.set('q', search)`,
		`params.set('status', status)`,
		`params.set('cache_status', cache)`,
		`params.set('provider', provider)`,
		`escapeHtml(r.provider)`,
		`['#requestSearch','#requestProvider'].forEach`,
		`params.set('cursor', requestCursorStack[requestPageIndex])`,
	} {
		if !strings.Contains(string(html), expected) {
			t.Errorf("dashboard is missing request-history UI contract %q", expected)
		}
	}
	if strings.Contains(string(html), "Prompt replay") || strings.Contains(string(html), `id="replay"`) {
		t.Fatal("dashboard still contains prompt replay controls")
	}
}
