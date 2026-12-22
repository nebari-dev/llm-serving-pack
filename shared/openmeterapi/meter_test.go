package openmeterapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/nebari-dev/llm-serving-pack/shared/openmeterapi"
)

func TestQueryMeter(t *testing.T) {
	var path string
	var query url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, query = r.URL.Path, r.URL.Query()
		_, _ = w.Write([]byte(`{"data":[
			{"groupBy":{"subject":"a"},"value":3,"windowStart":"2026-12-01T00:00:00Z"},
			{"groupBy":{"subject":null},"value":1,"windowStart":"2026-12-02T00:00:00Z"}
		]}`))
	}))
	defer srv.Close()
	c := openmeterapi.New(srv.URL, "", nil)
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	rows, err := openmeterapi.QueryMeter(context.Background(), c, openmeterapi.RequestsMeter, openmeterapi.MeterQuery{
		From: from, To: from.AddDate(0, 1, 0), WindowSize: "DAY",
		GroupBy: []string{"subject", "model"}, Filter: map[string]string{"limit": "exceeded"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []openmeterapi.MeterRow{
		{GroupBy: map[string]string{"subject": "a"}, Value: 3, WindowStart: from},
		{GroupBy: map[string]string{"subject": ""}, Value: 1, WindowStart: from.AddDate(0, 0, 1)},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Errorf("rows = %+v, want %+v", rows, want)
	}
	wantQuery := url.Values{
		"from": {"2026-12-01T00:00:00Z"}, "to": {"2027-01-01T00:00:00Z"}, "windowSize": {"DAY"},
		"groupBy": {"subject", "model"}, "filterGroupBy[limit]": {"exceeded"},
	}
	if path != "/api/v1/meters/llm_requests/query" || !reflect.DeepEqual(query, wantQuery) {
		t.Errorf("asked %s %v, want %v", path, query, wantQuery)
	}

	// With only a span, nothing else is sent: OpenMeter answers one total.
	if _, err := openmeterapi.QueryMeter(context.Background(), c, "m", openmeterapi.MeterQuery{From: from, To: from}); err != nil {
		t.Fatal(err)
	}
	if len(query) != 2 {
		t.Errorf("a bare query sent %v", query)
	}
}
