package proxy

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"nanogate/internal/store"
)

const (
	defaultRequestPageSize = 25
	maxRequestPageSize     = 100
)

func parseRequestFilters(values url.Values) (store.RequestFilters, error) {
	filters := store.RequestFilters{Limit: defaultRequestPageSize}
	if raw := values.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > maxRequestPageSize {
			return filters, fmt.Errorf("limit must be between 1 and %d", maxRequestPageSize)
		}
		filters.Limit = limit
	}
	if raw := values.Get("cursor"); raw != "" {
		cursor, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || cursor < 1 {
			return filters, fmt.Errorf("cursor must be a positive integer")
		}
		filters.Cursor = cursor
	}
	filters.Search = strings.TrimSpace(values.Get("q"))
	if len(filters.Search) > 200 {
		return filters, fmt.Errorf("search query must be at most 200 characters")
	}
	if raw := values.Get("status"); raw != "" {
		status, err := strconv.Atoi(raw)
		if err != nil || status < 100 || status > 599 {
			return filters, fmt.Errorf("status must be an HTTP status code between 100 and 599")
		}
		filters.StatusCode = &status
	}
	filters.Provider = strings.TrimSpace(values.Get("provider"))
	if len(filters.Provider) > 64 {
		return filters, fmt.Errorf("provider must be at most 64 characters")
	}
	filters.CacheStatus = strings.TrimSpace(values.Get("cache_status"))
	if len(filters.CacheStatus) > 64 {
		return filters, fmt.Errorf("cache_status must be at most 64 characters")
	}
	return filters, nil
}
