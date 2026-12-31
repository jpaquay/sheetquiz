package sheets

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type sheetsHardenR3RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn sheetsHardenR3RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func sheetsHardenR3JSONResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

type sheetsHardenR3ErrReader struct {
	err error
}

func (e sheetsHardenR3ErrReader) Read([]byte) (int, error) {
	return 0, e.err
}

func TestSheetsHardenR3OAuthRowByteLimit(t *testing.T) {
	const sheetID = "1AbCdEfGhIjKlMnOpQrStUvWxYz012345"

	t.Run("any_matrix_to_strings_bounded_exact_and_over", func(t *testing.T) {
		exactCell := strings.Repeat("a", maxCSVRowBytes)
		got, err := anyMatrixToStringsBounded([][]any{{exactCell}}, maxCSVRowBytes)
		if err != nil {
			t.Fatalf("exact maxCSVRowBytes returned error: %v", err)
		}
		if len(got) != 1 || len(got[0]) != 1 || len(got[0][0]) != maxCSVRowBytes {
			t.Fatalf("unexpected exact matrix result dimensions")
		}

		if _, err := anyMatrixToStringsBounded([][]any{{exactCell + "b"}}, maxCSVRowBytes); !errors.Is(err, ErrCSVRowTooLarge) {
			t.Fatalf("over single-cell err = %v, want ErrCSVRowTooLarge", err)
		}

		half := strings.Repeat("x", maxCSVRowBytes/2)
		if _, err := anyMatrixToStringsBounded([][]any{{half, half, "z"}}, maxCSVRowBytes); !errors.Is(err, ErrCSVRowTooLarge) {
			t.Fatalf("over multi-cell sum err = %v, want ErrCSVRowTooLarge", err)
		}

		// Mixed scalar types convert cleanly within bounds.
		mixed, err := anyMatrixToStringsBounded([][]any{{nil, "ok", float64(42.5), true, map[string]any{"k": "v"}}}, maxCSVRowBytes)
		if err != nil {
			t.Fatalf("mixed matrix err = %v", err)
		}
		if mixed[0][0] != "" || mixed[0][1] != "ok" || mixed[0][2] != "42.5" || mixed[0][3] != "true" || !strings.Contains(mixed[0][4], "k:v") {
			t.Fatalf("unexpected mixed conversion: %+v", mixed)
		}
	})

	t.Run("direct_batch_get_rejects_oversized_meta_and_questions_row", func(t *testing.T) {
		oversized := strings.Repeat("m", maxCSVRowBytes+1)
		for _, tc := range []struct {
			name     string
			metaVals [][]any
			qVals    [][]any
			wantPart string
		}{
			{
				name:     "oversized_meta_row",
				metaVals: [][]any{{"title"}, {oversized}},
				qVals:    [][]any{{"question", "option_a", "option_b", "correct_option"}, {"Q1?", "A", "B", "A"}},
				wantPart: "parse Meta CSV",
			},
			{
				name:     "oversized_questions_row",
				metaVals: [][]any{{"title"}, {"Quiz"}},
				qVals:    [][]any{{"question", "option_a", "option_b", "correct_option"}, {"Q1?", "A", "B", "A"}, {oversized}},
				wantPart: "parse Questions CSV",
			},
		} {
			payload, err := json.Marshal(map[string]any{
				"valueRanges": []map[string]any{
					{"range": "Meta", "values": tc.metaVals},
					{"range": "Questions", "values": tc.qVals},
				},
			})
			if err != nil {
				t.Fatalf("marshal payload: %v", err)
			}
			client := &http.Client{
				Transport: sheetsHardenR3RoundTripFunc(func(*http.Request) (*http.Response, error) {
					return sheetsHardenR3JSONResp(http.StatusOK, string(payload)), nil
				}),
			}
			_, err = loadFromURLWithOAuthClient(context.Background(), sheetID, "valid-oauth-token", "https://sheets.example.test", client)
			if !errors.Is(err, ErrCSVRowTooLarge) || !strings.Contains(err.Error(), tc.wantPart) {
				t.Errorf("%s: err = %v, want %q wrapping ErrCSVRowTooLarge", tc.name, err, tc.wantPart)
			}
		}
	})

	t.Run("oauth_fallback_rejects_oversized_row_with_and_without_meta", func(t *testing.T) {
		oversized := strings.Repeat("q", maxCSVRowBytes+1)
		for _, withMeta := range []bool{true, false} {
			name := "without_meta"
			metaResp := `{"properties":{"title":"Fallback"},"sheets":[{"properties":{"title":"MyQuestions"}}]}`
			ranges := []map[string]any{
				{"values": [][]any{{"question", "option_a", "option_b", "correct_option"}, {oversized, "A", "B", "A"}}},
			}
			if withMeta {
				name = "with_meta"
				metaResp = `{"properties":{"title":"Fallback"},"sheets":[{"properties":{"title":"Meta"}},{"properties":{"title":"Questions"}}]}`
				ranges = []map[string]any{
					{"values": [][]any{{"title"}, {"Fallback"}}},
					{"values": [][]any{{"question", "option_a", "option_b", "correct_option"}, {oversized, "A", "B", "A"}}},
				}
			}
			batchPayload, err := json.Marshal(map[string]any{"valueRanges": ranges})
			if err != nil {
				t.Fatalf("marshal batch payload: %v", err)
			}
			var step atomic.Int32
			client := &http.Client{
				Transport: sheetsHardenR3RoundTripFunc(func(*http.Request) (*http.Response, error) {
					switch step.Add(1) {
					case 1:
						return sheetsHardenR3JSONResp(http.StatusBadRequest, `{"error":{"message":"unable to parse range"}}`), nil
					case 2:
						return sheetsHardenR3JSONResp(http.StatusOK, metaResp), nil
					default:
						return sheetsHardenR3JSONResp(http.StatusOK, string(batchPayload)), nil
					}
				}),
			}
			_, err = loadFromURLWithOAuthClient(context.Background(), sheetID, "valid-oauth-token", "https://sheets.example.test", client)
			if !errors.Is(err, ErrCSVRowTooLarge) {
				t.Errorf("%s: err = %v, want ErrCSVRowTooLarge", name, err)
			}
		}
	})
}

func TestSheetsHardenR3SafeDialPreCanceledAndMixedIPs(t *testing.T) {
	t.Run("pre_canceled_context_skips_lookup_and_dial", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		lookupCalled := false
		dialCalled := false
		_, err := safeDialWithDeps(
			ctx,
			"tcp",
			"docs.google.com:443",
			func(context.Context, string) ([]net.IPAddr, error) {
				lookupCalled = true
				return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
			},
			func(context.Context, string, string) (net.Conn, error) {
				dialCalled = true
				return nil, errors.New("should not dial")
			},
		)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if lookupCalled || dialCalled {
			t.Fatalf("expected neither lookup nor dial on pre-canceled ctx (lookup=%v dial=%v)", lookupCalled, dialCalled)
		}
	})

	t.Run("blocks_mixed_safe_and_blocked_or_nil_ip", func(t *testing.T) {
		cases := []struct {
			name string
			ips  []net.IPAddr
		}{
			{"safe_plus_loopback", []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}, {IP: net.ParseIP("127.0.0.1")}}},
			{"safe_plus_siit_private", []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}, {IP: net.ParseIP("::ffff:10.0.0.1")}}},
			{"safe_plus_nil_ip", []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}, {IP: nil}}},
		}
		for _, tc := range cases {
			dialCalled := false
			_, err := safeDialWithDeps(
				context.Background(),
				"tcp",
				"docs.google.com:443",
				func(context.Context, string) ([]net.IPAddr, error) { return tc.ips, nil },
				func(context.Context, string, string) (net.Conn, error) {
					dialCalled = true
					return nil, nil
				},
			)
			if err == nil || !strings.Contains(err.Error(), "blocked destination IP") {
				t.Errorf("%s: err = %v, want blocked destination IP", tc.name, err)
			}
			if dialCalled {
				t.Errorf("%s: dial must not be called when any resolved IP is blocked", tc.name)
			}
		}
	})

	t.Run("blocks_internal_hostnames_before_lookup", func(t *testing.T) {
		for _, host := range []string{"localhost:443", "metadata.goog:443", "svc.internal:443", "pod.svc:443", "printer.local:443"} {
			lookupCalled := false
			_, err := safeDialWithDeps(
				context.Background(),
				"tcp",
				host,
				func(context.Context, string) ([]net.IPAddr, error) {
					lookupCalled = true
					return nil, nil
				},
				func(context.Context, string, string) (net.Conn, error) { return nil, nil },
			)
			if err == nil || !strings.Contains(err.Error(), "blocked destination host") || lookupCalled {
				t.Errorf("host %q: err=%v lookupCalled=%v, want blocked before lookup", host, err, lookupCalled)
			}
		}
	})
}

func TestSheetsHardenR3MalformedRowsAndTokenBounds(t *testing.T) {
	const sheetID = "1AbCdEfGhIjKlMnOpQrStUvWxYz012345"

	// Malformed bearer tokens rejected without making any HTTP request.
	var called atomic.Int32
	client := &http.Client{
		Transport: sheetsHardenR3RoundTripFunc(func(*http.Request) (*http.Response, error) {
			called.Add(1)
			return nil, errors.New("should not call network")
		}),
	}
	for _, badTok := range []string{"", "   ", "has space", "has\ttab", "has\r\ntok", "has\x00nul", "has\x7fdel"} {
		if _, err := loadFromURLWithOAuthClient(context.Background(), sheetID, badTok, "https://sheets.example.test", client); !errors.Is(err, ErrOAuthTokenExpired) {
			t.Errorf("bad token %q: err = %v, want ErrOAuthTokenExpired", badTok, err)
		}
	}
	if called.Load() != 0 {
		t.Fatalf("expected 0 HTTP calls for invalid bearer tokens, got %d", called.Load())
	}

	// Reader error propagation and exact MaxCSVBytes boundary.
	sentinel := errors.New("boom-read")
	if _, err := ParseCSV(sheetID, sheetsHardenR3ErrReader{err: sentinel}, strings.NewReader("")); !errors.Is(err, sentinel) {
		t.Fatalf("ParseCSV meta reader err = %v, want %v", err, sentinel)
	}
	if _, err := ParseCSV(sheetID, strings.NewReader(""), sheetsHardenR3ErrReader{err: sentinel}); !errors.Is(err, sentinel) {
		t.Fatalf("ParseCSV questions reader err = %v, want %v", err, sentinel)
	}
	overCSV := strings.Repeat("a", MaxCSVBytes+1)
	if _, err := ParseCSV(sheetID, strings.NewReader(overCSV), strings.NewReader("")); !errors.Is(err, ErrCSVTooLarge) {
		t.Fatalf("ParseCSV oversized err = %v, want ErrCSVTooLarge", err)
	}

	// ParseRows rejects unsafe image_url / webhook_url and =IMAGE(...) non-HTTPS formulas.
	baseHeader := []string{"question", "type", "option_a", "option_b", "correct_option", "correct_answer", "tolerance", "image_url"}
	for _, badImg := range []string{
		`=IMAGE("javascript:alert(1)")`,
		`=IMAGE("http://cdn.example.test/a.png")`,
		"https://user:pass@cdn.example.test/a.png",
		"https://127.0.0.1/a.png",
		"https://[::ffff:169.254.169.254]/latest",
		"https://0x7f000001/a.png",
		"https://cdn.example.test/\u202ea.png",
		"https://cdn.example.test/" + strings.Repeat("x", MaxURLLength),
	} {
		_, err := ParseRows(sheetID, nil, [][]string{
			baseHeader,
			{"Q?", "mcq", "A", "B", "A", "", "", badImg},
		})
		if err == nil {
			t.Errorf("ParseRows accepted unsafe image_url %q", badImg)
		}
	}

	// ParseRows rejects non-finite, underscore, hex, and negative tolerance number inputs.
	for _, badNum := range []string{"NaN", "Inf", "+Inf", "-Inf", "1_000", "0x10", "1e1000"} {
		_, err := ParseRows(sheetID, nil, [][]string{
			baseHeader,
			{"Num?", "number", "", "", "", badNum, "0", ""},
		})
		if err == nil {
			t.Errorf("ParseRows accepted invalid number answer %q", badNum)
		}
	}
	spec, err := ParseRows(sheetID, nil, [][]string{
		baseHeader,
		{"Zero tol?", "number", "", "", "", "42", "-0", `=IMAGE("https://cdn.example.test/pic.png")`},
	})
	if err != nil {
		t.Fatalf("ParseRows valid -0 tolerance failed: %v", err)
	}
	if math.Signbit(spec.Questions[0].Tolerance) || spec.Questions[0].Tolerance != 0 {
		t.Fatalf("expected +0.0 tolerance, got %v (signbit=%v)", spec.Questions[0].Tolerance, math.Signbit(spec.Questions[0].Tolerance))
	}
	if spec.Questions[0].ImageURL != "https://cdn.example.test/pic.png" {
		t.Fatalf("ImageURL = %q, want normalized HTTPS URL", spec.Questions[0].ImageURL)
	}
}

func TestSheetsHardenR3ConcurrentOAuthAndParseRace(t *testing.T) {
	const sheetID = "1AbCdEfGhIjKlMnOpQrStUvWxYz012345"
	validBatch, err := json.Marshal(map[string]any{
		"valueRanges": []map[string]any{
			{"range": "Meta", "values": [][]any{{"title", "lang"}, {"Race Quiz", "en"}}},
			{"range": "Questions", "values": [][]any{
				{"question", "option_a", "option_b", "correct_option"},
				{"2+2?", "3", "4", "B"},
			}},
		},
	})
	if err != nil {
		t.Fatalf("marshal validBatch: %v", err)
	}
	oversizedBatch, err := json.Marshal(map[string]any{
		"valueRanges": []map[string]any{
			{"range": "Meta", "values": [][]any{{"title"}, {"Race Quiz"}}},
			{"range": "Questions", "values": [][]any{
				{"question", "option_a", "option_b", "correct_option"},
				{strings.Repeat("z", maxCSVRowBytes+1), "A", "B", "A"},
			}},
		},
	})
	if err != nil {
		t.Fatalf("marshal oversizedBatch: %v", err)
	}

	var reqCount atomic.Int64
	client := &http.Client{
		Transport: sheetsHardenR3RoundTripFunc(func(*http.Request) (*http.Response, error) {
			if reqCount.Add(1)%2 == 0 {
				return sheetsHardenR3JSONResp(http.StatusOK, string(oversizedBatch)), nil
			}
			return sheetsHardenR3JSONResp(http.StatusOK, string(validBatch)), nil
		}),
	}

	const workers = 12
	start := make(chan struct{})
	errCh := make(chan error, workers)
	var wg sync.WaitGroup

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			for j := 0; j < 20; j++ {
				ctx := context.Background()
				if (id+j)%5 == 0 {
					c, cancel := context.WithCancel(ctx)
					cancel()
					_, err := safeDialWithDeps(c, "tcp", "docs.google.com:443",
						func(context.Context, string) ([]net.IPAddr, error) { return nil, errors.New("unexpected lookup") },
						func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("unexpected dial") },
					)
					if !errors.Is(err, context.Canceled) {
						errCh <- errors.New("expected context.Canceled from safeDialWithDeps")
						return
					}
				}
				spec, err := loadFromURLWithOAuthClient(ctx, sheetID, "tok-r3", "https://sheets.example.test", client)
				if err != nil {
					if !errors.Is(err, ErrCSVRowTooLarge) {
						errCh <- err
						return
					}
				} else if spec.Title != "Race Quiz" || len(spec.Questions) != 1 {
					errCh <- errors.New("unexpected parsed spec")
					return
				}
				_ = NormalizeImageURL("https://drive.google.com/file/d/ABCDEFGHIJ12/view")
			}
		}(i)
	}

	close(start)
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("concurrent sheets race check failed: %v", err)
	}
}
