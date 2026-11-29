package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

type stubVerifier map[string]Principal

func (s stubVerifier) VerifyAccessToken(rawToken string) (Principal, error) {
	principal, ok := s[rawToken]
	if !ok {
		return Principal{}, errors.New("invalid")
	}
	return principal, nil
}

func TestRequireBearer(t *testing.T) {
	gin.SetMode(gin.TestMode)
	verifier := stubVerifier{"good": {UserID: "user-1", Roles: []string{"USER"}}, "blank": {}}
	router := gin.New()
	router.Use(Correlation())
	router.GET("/me", RequireBearer(verifier), func(c *gin.Context) {
		principal, ok := PrincipalFrom(c)
		if !ok {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.JSON(http.StatusOK, gin.H{"userId": principal.UserID, "admin": principal.HasRole("ADMIN")})
	})

	cases := []struct {
		name, header string
		want         int
	}{
		{"missing header", "", http.StatusUnauthorized},
		{"wrong scheme", "Basic good", http.StatusUnauthorized},
		{"empty token", "Bearer ", http.StatusUnauthorized},
		{"invalid token", "Bearer forged", http.StatusUnauthorized},
		{"token without subject", "Bearer blank", http.StatusUnauthorized},
		{"valid token", "Bearer good", http.StatusOK},
		{"case-insensitive scheme", "bearer good", http.StatusOK},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			// A caller-supplied identity in the query string must be ignored.
			request := httptest.NewRequest(http.MethodGet, "/me?userId=attacker&roles=ADMIN", nil)
			if testCase.header != "" {
				request.Header.Set("Authorization", testCase.header)
			}
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, request)
			if recorder.Code != testCase.want {
				t.Fatalf("status = %d, want %d", recorder.Code, testCase.want)
			}
			if testCase.want == http.StatusUnauthorized {
				var problem Problem
				if err := json.Unmarshal(recorder.Body.Bytes(), &problem); err != nil {
					t.Fatal(err)
				}
				if problem.Detail != authenticationRequired || problem.Instance != "/me" || problem.Type != "urn:problem-type:401" {
					t.Fatalf("unexpected problem: %+v", problem)
				}
				return
			}
			var body struct {
				UserID string `json:"userId"`
				Admin  bool   `json:"admin"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.UserID != "user-1" || body.Admin {
				t.Fatalf("principal = %+v, want the verified token identity", body)
			}
		})
	}
}
