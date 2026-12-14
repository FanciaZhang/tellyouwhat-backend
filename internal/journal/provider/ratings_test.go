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
		`{"items":[{"type":"food","name":" 茶,] ","bbox":[0,20,700,1000]}]}`,
		`[{"type":"food","name":"茶,]","bbox":["0","20",700.0,1000,]},]`,
		"```json\n" + `{"items":[{"type":"food","name":"茶,]","bbox":[0,20,700,1000]},],}` + "\n```",
		`{"items":[null,{"type":"food","name":"汤","bbox":[null,0,3,7]},{"type":"food","name":"茶,]","bbox":[0,20,700,1000]},{"type":"food","name":"茶","bbox":[0,20,700,1000]}]}`,
	} {
		got, err := parseRatingItems(raw)
		if err != nil || !reflect.DeepEqual(got, []RatingItem{{"food", "茶,]", []int{0, 20, 700, 1000}}}) {
			t.Errorf("%q -> %v, %v", raw, got, err)
		}
	}
	for _, raw := range []string{`null`, `{}`, `{"items":null}`, `{"items":[{"type":"food","name":"汤","bbox":[false,0,3,7]}]}`, `[{"type":"food","name":"汤","bbox":[0,0,0.9,1]}]`, `{"items":[`, `{"items":[{"type":"food","name":"汤","bbox":[0,0,3,1001]}]}`} {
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
	got, err := parseRatingItems(`{"items":[{"type":"environment","name":"环境","bbox":[0,0,999,999]}]}`)
	if err != nil || !reflect.DeepEqual(got, []RatingItem{{"environment", "环境", []int{0, 0, 1000, 1000}}}) {
		t.Fatalf("room crop %v, %v", got, err)
	}
}

func TestRatingDimensionComesFromTypeOnly(t *testing.T) {
	rows, err := parseRatingItems(`[{"type":"environment","name":"餐厅内景","bbox":[1,1,997,998]},{"type":"service","name":"服务","bbox":[0,0,40,40]},{"type":"food","name":"环境","bbox":[4,4,30,30]}]`)
	if err != nil || len(rows) != 2 || rows[0].Type != "environment" || rows[0].Name != "环境" || rows[1].Type != "food" {
		t.Fatal(rows, err)
	}
}
