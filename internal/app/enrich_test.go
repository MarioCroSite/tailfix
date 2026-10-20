package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailfix/internal/adapters/scm/github"
	"tailfix/internal/domain"
	"tailfix/internal/ports"
)

func TestEnrichWithSource(t *testing.T) {
	const javaFrame = "at com.example.UserService.getUser(UserService.java:42)"
	const expectedPath = "src/main/java/com/example/UserService.java"
	const fileContent = "source code here"

	tests := []struct {
		name        string
		message     string
		fetcherFn   func(serverURL string) ports.FileFetcher
		wantLen     int
		wantPath    string
		wantContent string
	}{
		{
			name:    "fetcher nil",
			message: javaFrame,
			fetcherFn: func(_ string) ports.FileFetcher {
				return nil
			},
			wantLen: 0,
		},
		{
			name:    "frame found",
			message: javaFrame,
			fetcherFn: func(serverURL string) ports.FileFetcher {
				return github.NewWithBaseURL(github.Config{
					Token:      "test-token",
					Owner:      "owner",
					Repo:       "repo",
					BaseBranch: "main",
				}, serverURL)
			},
			wantLen:     1,
			wantPath:    expectedPath,
			wantContent: fileContent,
		},
		{
			name:    "frame 404",
			message: javaFrame,
			fetcherFn: func(serverURL string) ports.FileFetcher {
				return github.NewWithBaseURL(github.Config{
					Token:      "test-token",
					Owner:      "owner",
					Repo:       "repo",
					BaseBranch: "main",
				}, serverURL)
			},
			wantLen: 0,
		},
	}

	foundServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "UserService.java") {
			resp := map[string]string{
				"encoding": "base64",
				"content":  base64.StdEncoding.EncodeToString([]byte(fileContent)),
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(resp)
			return
		}
		http.NotFound(w, r)
	}))
	defer foundServer.Close()

	notFoundServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer notFoundServer.Close()

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var serverURL string
			switch tt.name {
			case "frame found":
				serverURL = foundServer.URL
			default:
				serverURL = notFoundServer.URL
			}

			fetcher := tt.fetcherFn(serverURL)
			inc := domain.Incident{
				Events: []domain.LogEvent{
					{Message: tt.message},
				},
			}

			result := enrichWithSource(context.Background(), inc, fetcher)

			require.Len(t, result.SourceFiles, tt.wantLen)
			if tt.wantLen > 0 {
				assert.Equal(t, tt.wantPath, result.SourceFiles[0].Path)
				assert.Equal(t, tt.wantContent, result.SourceFiles[0].Content)
			}
		})
	}
}
