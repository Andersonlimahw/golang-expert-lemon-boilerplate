package application_test

import (
	"context"
	"fmt"
	"math"
	"testing"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

func TestGetPaymentAccessMatrix(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	view := h.mustCreate(t, alice, "mine")
	unknown := domain.PaymentID("99999999-9999-4999-8999-999999999999")

	tests := []struct {
		name      string
		principal application.Principal
		id        domain.PaymentID
		wantKind  error
	}{
		{"owner", alice, view.ID, nil},
		{"admin reads any", admin, view.ID, nil},
		{"fraud reviewer reads any", reviewer, view.ID, nil},
		{"other user gets not found", bob, view.ID, domain.ErrNotFound},
		{"other user and unknown id are indistinguishable", bob, unknown, domain.ErrNotFound},
		{"owner unknown id", alice, unknown, domain.ErrNotFound},
		{"no role is forbidden before lookup", nobody, view.ID, domain.ErrForbidden},
		{"anonymous is forbidden", application.Principal{Roles: []application.Role{application.RoleUser}}, view.ID, domain.ErrForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := h.get.Execute(ctx, tc.principal, tc.id)
			if tc.wantKind != nil {
				requireKind(t, err, tc.wantKind, "")
				if tc.wantKind == domain.ErrNotFound && err.Error() != "Payment not found with id: "+string(tc.id) {
					t.Fatalf("not-found message differs and could disclose existence: %q", err.Error())
				}
				return
			}
			if err != nil || !sameView(got, view) {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}

func TestListMyPaymentsIsOwnerScopedEvenForAdmin(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	for i := range 3 {
		h.mustCreate(t, alice, fmt.Sprintf("a-%d", i))
	}
	adminOwn := h.mustCreate(t, admin, "admin-own")
	page, _ := application.NewPageRequest(nil, nil, "")

	got, err := h.listMine.Execute(ctx, admin, page)
	if err != nil {
		t.Fatal(err)
	}
	if got.TotalElements != 1 || len(got.Items) != 1 || got.Items[0].ID != adminOwn.ID {
		t.Fatalf("admin page = %+v", got)
	}
	got, err = h.listMine.Execute(ctx, alice, page)
	if err != nil || got.TotalElements != 3 {
		t.Fatalf("alice page = %+v, %v", got, err)
	}
	for _, item := range got.Items {
		if item.UserID != alice.UserID {
			t.Fatal("foreign payment leaked into the owner page")
		}
	}
	empty, err := h.listMine.Execute(ctx, bob, page)
	if err != nil || empty.Items == nil || len(empty.Items) != 0 || empty.TotalPages != 0 {
		t.Fatalf("empty page = %+v, %v", empty, err)
	}
	_, err = h.listMine.Execute(ctx, reviewer, page)
	requireKind(t, err, domain.ErrForbidden, "")
}

func TestListMyPaymentsOrderingAndPaging(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	var created []domain.PaymentID
	for i := range 5 {
		created = append(created, h.mustCreate(t, alice, fmt.Sprintf("p-%d", i)).ID)
	}
	size := 2
	tests := []struct {
		sort      string
		page      int
		wantIDs   []domain.PaymentID
		wantSort  string
		wantPages int
	}{
		{"", 0, []domain.PaymentID{created[4], created[3]}, "createdAt,desc", 3},
		{"createdAt,desc", 2, []domain.PaymentID{created[0]}, "createdAt,desc", 3},
		{"createdAt,asc", 0, []domain.PaymentID{created[0], created[1]}, "createdAt,asc", 3},
		{"createdAt,asc", 3, nil, "createdAt,asc", 3},
	}
	for _, tc := range tests {
		t.Run(fmt.Sprintf("%s/%d", tc.sort, tc.page), func(t *testing.T) {
			page := tc.page
			request, err := application.NewPageRequest(&page, &size, tc.sort)
			if err != nil {
				t.Fatal(err)
			}
			got, err := h.listMine.Execute(ctx, alice, request)
			if err != nil {
				t.Fatal(err)
			}
			if got.Sort != tc.wantSort || got.TotalPages != tc.wantPages || got.TotalElements != 5 ||
				got.Page != tc.page || got.Size != size || len(got.Items) != len(tc.wantIDs) {
				t.Fatalf("page = %+v", got)
			}
			for i, id := range tc.wantIDs {
				if got.Items[i].ID != id {
					t.Fatalf("item %d = %s, want %s", i, got.Items[i].ID, id)
				}
			}
		})
	}
}

func TestListUnderReview(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	h.mustCreate(t, alice, "clear")
	held1 := h.mustCreateHeld(t, alice, "held-1")
	held2 := h.mustCreateHeld(t, bob, "held-2")
	page, _ := application.NewPageRequest(nil, nil, "createdAt,asc")

	for _, principal := range []application.Principal{admin, reviewer} {
		got, err := h.listReview.Execute(ctx, principal, page)
		if err != nil {
			t.Fatal(err)
		}
		if got.TotalElements != 2 || got.Items[0].ID != held1.ID || got.Items[1].ID != held2.ID {
			t.Fatalf("queue = %+v", got)
		}
	}
	for _, principal := range []application.Principal{alice, nobody} {
		_, err := h.listReview.Execute(ctx, principal, page)
		requireKind(t, err, domain.ErrForbidden, "")
	}
	if _, err := h.review.Execute(ctx, reviewer, held1.ID, "APPROVE"); err != nil {
		t.Fatal(err)
	}
	got, _ := h.listReview.Execute(ctx, admin, page)
	if got.TotalElements != 1 || got.Items[0].ID != held2.ID {
		t.Fatalf("queue after approve = %+v", got)
	}
}

func TestNewPageRequest(t *testing.T) {
	ptr := func(v int) *int { return &v }
	tests := []struct {
		name    string
		page    *int
		size    *int
		sort    string
		want    application.PageRequest
		wantMsg string
	}{
		{name: "defaults", want: application.PageRequest{Page: 0, Size: 20, Sort: application.SortCreatedAtDesc}},
		{name: "explicit asc", page: ptr(3), size: ptr(50), sort: "createdAt,asc", want: application.PageRequest{Page: 3, Size: 50, Sort: application.SortCreatedAtAsc}},
		{name: "trimmed sort", sort: " createdAt,desc ", want: application.PageRequest{Page: 0, Size: 20, Sort: application.SortCreatedAtDesc}},
		{name: "size 1", size: ptr(1), want: application.PageRequest{Size: 1, Sort: application.SortCreatedAtDesc}},
		{name: "size 100", size: ptr(100), want: application.PageRequest{Size: 100, Sort: application.SortCreatedAtDesc}},
		{name: "offset exactly 10000", page: ptr(100), size: ptr(100), want: application.PageRequest{Page: 100, Size: 100, Sort: application.SortCreatedAtDesc}},
		{name: "page 10000 size 1", page: ptr(10000), size: ptr(1), want: application.PageRequest{Page: 10000, Size: 1, Sort: application.SortCreatedAtDesc}},
		{name: "negative page", page: ptr(-1), wantMsg: "page must be greater than or equal to 0"},
		{name: "min int page", page: ptr(math.MinInt), wantMsg: "page must be greater than or equal to 0"},
		{name: "size zero", size: ptr(0), wantMsg: "size must be between 1 and 100"},
		{name: "size negative", size: ptr(-5), wantMsg: "size must be between 1 and 100"},
		{name: "size 101", size: ptr(101), wantMsg: "size must be between 1 and 100"},
		{name: "offset 10100", page: ptr(101), size: ptr(100), wantMsg: "page is too large; page * size must be <= 10000"},
		{name: "page 10001 size 1", page: ptr(10001), size: ptr(1), wantMsg: "page is too large; page * size must be <= 10000"},
		{name: "overflowing product", page: ptr(math.MaxInt), size: ptr(2), wantMsg: "page is too large; page * size must be <= 10000"},
		{name: "overflowing product size 100", page: ptr(math.MaxInt/50 + 1), size: ptr(100), wantMsg: "page is too large; page * size must be <= 10000"},
		{name: "page checked before size", page: ptr(-1), size: ptr(0), wantMsg: "page must be greater than or equal to 0"},
		{name: "offset checked before sort", page: ptr(1000), size: ptr(100), sort: "bad", wantMsg: "page is too large; page * size must be <= 10000"},
		{name: "uppercase direction", sort: "createdAt,DESC", wantMsg: "sort must be one of: createdAt,desc, createdAt,asc"},
		{name: "bare field", sort: "createdAt", wantMsg: "sort must be one of: createdAt,desc, createdAt,asc"},
		{name: "other field", sort: "amount,desc", wantMsg: "sort must be one of: createdAt,desc, createdAt,asc"},
		{name: "space after comma", sort: "createdAt, desc", wantMsg: "sort must be one of: createdAt,desc, createdAt,asc"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := application.NewPageRequest(tc.page, tc.size, tc.sort)
			if tc.wantMsg != "" {
				requireKind(t, err, domain.ErrValidation, tc.wantMsg)
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("NewPageRequest = %+v, %v; want %+v", got, err, tc.want)
			}
			if got.Offset() > application.MaxOffset {
				t.Fatalf("offset %d above cap", got.Offset())
			}
		})
	}
}

func TestNewPageTotalPages(t *testing.T) {
	request := application.PageRequest{Page: 0, Size: 20, Sort: application.SortCreatedAtDesc}
	for total, want := range map[int64]int{0: 0, 1: 1, 20: 1, 21: 2, 10_000: 500} {
		if got := application.NewPage[int](nil, request, total); got.TotalPages != want || got.Items == nil {
			t.Fatalf("total %d: pages %d, want %d", total, got.TotalPages, want)
		}
	}
}
