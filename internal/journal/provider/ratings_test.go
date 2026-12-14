package provider

import (
	"context"
	"errors"
	"io"
	"reflect"
	"testing"
)

func TestRatingRepairKeepsOnlyGroundedRows(t *testing.T) {
	for _, raw := range []string{
		`{"items":[{"name":" 茶,] ","bbox":[0,20,700,1000]}]}`,
		`[{"name":"茶,]","bbox":["0","20",700.0,1000,]},]`,
		"```json\n" + `{"items":[{"name":"茶,]","bbox":[0,20,700,1000]},],}` + "\n```",
		`{"items":[null,{"name":"汤","bbox":[null,0,3,7]},{"name":"茶,]","bbox":[0,20,700,1000]},{"name":"茶","bbox":[0,20,700,1000]}]}`,
	} {
		got, err := parseRatingItems(raw)
		if err != nil || !reflect.DeepEqual(got, []RatingItem{{"茶,]", []int{0, 20, 700, 1000}}}) {
			t.Errorf("%q -> %v, %v", raw, got, err)
		}
	}
	for _, raw := range []string{`null`, `{}`, `{"items":null}`, `{"items":[{"name":"汤","bbox":[false,0,3,7]}]}`, `[{"name":"汤","bbox":[0,0,0.9,1]}]`, `{"items":[`, `{"items":[{"name":"汤","bbox":[0,0,3,1001]}]}`} {
		if _, err := parseRatingItems(raw); !errors.Is(err, ErrInvalidResult) {
			t.Errorf("accepted %q", raw)
		}
	}
	if got, err := parseRatingItems(`{"items":[]}`); err != nil || got == nil || len(got) != 0 {
		t.Fatal("unrelated photo must not retry")
	}
}

func TestRetryRatingPolicy(t *testing.T) {
	for _, err := range []error{providerStatus(400), providerStatus(401), providerStatus(403), providerStatus(429), context.Canceled, ErrRefusal} {
		if RetryRating(err) {
			t.Errorf("unexpected retry for %v", err)
		}
	}
	for _, err := range []error{providerStatus(503), io.ErrUnexpectedEOF, ErrInvalidResult} {
		if !RetryRating(err) {
			t.Errorf("missing retry for %v", err)
		}
	}
}

func TestRoomKeepsEntirePhoto(t *testing.T) {
	got, err := parseRatingItems(`{"items":[{"name":"环境","bbox":[0,0,999,999]}]}`)
	if err != nil || !reflect.DeepEqual(got, []RatingItem{{"环境", []int{0, 0, 1000, 1000}}}) {
		t.Fatalf("room crop %v, %v", got, err)
	}
}
