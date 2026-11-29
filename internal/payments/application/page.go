package application

import (
	"fmt"
	"strings"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

// Pagination limits shared by every payments list.
const (
	DefaultPage     = 0
	DefaultPageSize = 20
	MaxPageSize     = 100
	MaxOffset       = 10_000
)

// Sort is an allow-listed list ordering. Ties always break on id in the same
// direction, so pages are stable for a static dataset.
type Sort string

// Allowed sorts (case-sensitive).
const (
	SortCreatedAtDesc Sort = "createdAt,desc"
	SortCreatedAtAsc  Sort = "createdAt,asc"
)

// PageRequest is a validated offset page request.
type PageRequest struct {
	Page int
	Size int
	Sort Sort
}

// Offset returns Page*Size; validation guarantees it is at most MaxOffset.
func (r PageRequest) Offset() int { return r.Page * r.Size }

// NewPageRequest validates raw page parameters. nil page/size and a blank sort
// take the defaults (0, 20, createdAt,desc). Checks run in the reference
// order: page, size, offset (without integer overflow), then sort. The sort is
// trimmed but otherwise case-sensitive.
func NewPageRequest(page, size *int, sort string) (PageRequest, error) {
	request := PageRequest{Page: DefaultPage, Size: DefaultPageSize, Sort: SortCreatedAtDesc}
	if page != nil {
		request.Page = *page
	}
	if size != nil {
		request.Size = *size
	}
	if request.Page < 0 {
		return PageRequest{}, domain.NewError(domain.ErrValidation, "page must be greater than or equal to 0")
	}
	if request.Size < 1 || request.Size > MaxPageSize {
		return PageRequest{}, domain.NewError(domain.ErrValidation,
			fmt.Sprintf("size must be between 1 and %d", MaxPageSize))
	}
	// size >= 1, so page > MaxOffset/size is exactly page*size > MaxOffset
	// without ever computing a product that could overflow.
	if request.Page > MaxOffset/request.Size {
		return PageRequest{}, domain.NewError(domain.ErrValidation,
			fmt.Sprintf("page is too large; page * size must be <= %d", MaxOffset))
	}
	switch trimmed := strings.TrimSpace(sort); trimmed {
	case "":
	case string(SortCreatedAtDesc), string(SortCreatedAtAsc):
		request.Sort = Sort(trimmed)
	default:
		return PageRequest{}, domain.NewError(domain.ErrValidation,
			"sort must be one of: createdAt,desc, createdAt,asc")
	}
	return request, nil
}

// Page is a page of items in the API shape.
type Page[T any] struct {
	Items         []T    `json:"items"`
	Page          int    `json:"page"`
	Size          int    `json:"size"`
	TotalElements int64  `json:"totalElements"`
	TotalPages    int    `json:"totalPages"`
	Sort          string `json:"sort"`
}

// NewPage builds a page; totalPages is ceil(totalElements/size).
func NewPage[T any](items []T, request PageRequest, totalElements int64) Page[T] {
	if items == nil {
		items = []T{}
	}
	totalPages := 0
	if request.Size > 0 && totalElements > 0 {
		totalPages = int((totalElements + int64(request.Size) - 1) / int64(request.Size))
	}
	return Page[T]{
		Items:         items,
		Page:          request.Page,
		Size:          request.Size,
		TotalElements: totalElements,
		TotalPages:    totalPages,
		Sort:          string(request.Sort),
	}
}
