package provider

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

func TestRatingRepairKeepsOnlyGroundedRows(t *testing.T) {
	for _, raw := range []string{
		`{"items":[{"type":"food","name":" 茶,] ","bbox":[0,20,700,1000]}]}`,
		`[{"type":"food","name":"茶,]","bbox":["0","20",700.0,1000,]},]`,
		"```json\n" + `{"items":[{"type":"food","name":"茶,]","bbox":[0,20,700,1000]},],}` + "\n```",
		`{"items":[null,{"type":"food","name":"汤","bbox":[null,0,3,7]},{"type":"food","name":"茶,]","bbox":[0,20,700,1000]},{"type":"food","name":"茶","bbox":[0,20,700,1000]}]}`,
	} {
		got, err := (RatingRequest{Photos: []string{"jpeg"}}).parse(raw)
		if err != nil || !reflect.DeepEqual(got, []RatingItem{{Image: 1, Type: "food", Name: "茶,]", Box: []int{0, 20, 700, 1000}}}) {
			t.Errorf("%q -> %v, %v", raw, got, err)
		}
	}
	for _, raw := range []string{`null`, `{}`, `{"items":null}`, `{"items":[{"type":"food","name":"汤","bbox":[false,0,3,7]}]}`, `[{"type":"food","name":"汤","bbox":[0,0,0.9,1]}]`, `{"items":[`, `{"items":[{"type":"food","name":"汤","bbox":[0,0,3,1001]}]}`} {
		if _, err := (RatingRequest{Photos: []string{"jpeg"}}).parse(raw); !errors.Is(err, ErrInvalidResult) {
			t.Errorf("accepted %q", raw)
		}
	}
	if got, err := (RatingRequest{Photos: []string{"jpeg"}}).parse(`{"items":[]}`); err != nil || got == nil || len(got) != 0 {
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
	got, err := (RatingRequest{Photos: []string{"jpeg"}}).parse(`{"items":[{"type":"environment","name":"环境","bbox":[0,0,999,999]}]}`)
	if err != nil || !reflect.DeepEqual(got, []RatingItem{{Image: 1, Type: "environment", Name: "环境", Box: []int{0, 0, 1000, 1000}}}) {
		t.Fatalf("room crop %v, %v", got, err)
	}
}

func TestRatingDimensionComesFromTypeOnly(t *testing.T) {
	rows, err := (RatingRequest{Photos: []string{"jpeg"}}).parse(`[{"type":"environment","name":"餐厅内景","bbox":[1,1,997,998]},{"type":"service","name":"服务","bbox":[0,0,40,40]},{"type":"food","name":"环境","bbox":[4,4,30,30]}]`)
	if err != nil || len(rows) != 2 || rows[0].Type != "environment" || rows[0].Name != "环境" || rows[1].Type != "food" {
		t.Fatal(rows, err)
	}
}

func TestGroupedGroundingAndIndependentReviews(t *testing.T) {
	req := RatingRequest{Photos: []string{"first", "second"}, Targets: []string{"服务"}, Excerpt: "汤很鲜，服务很差"}
	raw := `[{"type":"food","image":2,"name":"汤","bbox":[0,2,6,8],"score":"4.5","comment":"很鲜"},{"type":"food","image":1,"name":"汤","bbox":[0,1,4,8]},{"type":"food","image":1,"name":"面","bbox":[0,2,6,8],"score":"oops"},{"type":"food","image":3,"name":"茶","bbox":[1,2,6,8]},{"type":"review","target":1,"score":0},{"type":"review","target":2,"score":5}]`
	rows, err := req.parse(raw)
	if err != nil || len(rows) != 3 || rows[0].Image != 2 || *rows[0].Score != 4.5 || rows[1].Score != nil || rows[2].Name != "服务" || *rows[2].Score != 0 {
		t.Fatal(rows, err)
	}
	req.Excerpt = ""
	rows, err = req.parse(raw)
	if err != nil || len(rows) != 2 || rows[0].Score != nil || rows[0].Comment != "" {
		t.Fatal(rows, err)
	}
}

func TestDuplicateDishKeepsReviewAndTighterBox(t *testing.T) {
	req := RatingRequest{Photos: []string{"one", "two"}, Excerpt: "鸡汤好喝"}
	rows, err := req.parse(`[{"type":"food","image":1,"name":"鸡汤","bbox":[0,0,1000,1000]},{"type":"food","image":2,"name":"鸡汤","bbox":[20,30,890,900],"score":4,"comment":"好喝"}]`)
	if err != nil || len(rows) != 1 || rows[0].Image != 2 || rows[0].Comment != "好喝" || *rows[0].Score != 4 {
		t.Fatal(rows, err)
	}
}

func TestRatingReviewCorrectsUniqueNamesAndSkipsAmbiguousIndices(t *testing.T) {
	req := RatingRequest{Excerpt: "服务很好，环境很差。", Targets: []string{"环境", "服务", "卫生", "卫生"}}
	rows, err := req.parse(`[{"type":"review","name":"服务","target":1,"score":4.5},{"type":"review","name":"环境","target":0,"score":0},{"type":"review","name":"卫生","target":1,"score":1},{"type":"review","name":"不相关","target":1,"score":2}]`)
	if err != nil || len(rows) != 2 || rows[0].Target != 2 || *rows[0].Score != 4.5 || rows[1].Target != 1 || *rows[1].Score != 0 {
		t.Fatal(rows, err)
	}
}

func TestRatingBlankReviewsAreNotRetryableFailures(t *testing.T) {
	req := RatingRequest{Excerpt: "去了泳池。", Targets: []string{"水质", "水温"}}
	rows, err := req.parse(`[{"type":"review","name":"水质","target":1,"score":-1,"comment":""},{"type":"review","name":"水温","target":2,"score":"-1","comment":""}]`)
	if err != nil || rows == nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	if _, err := req.parse(`[{"type":"review","name":"水质","target":1,"score":"oops","comment":""}]`); !errors.Is(err, ErrInvalidResult) {
		t.Fatal(err)
	}
}

func TestRatingDetectsDishesIndependentlyOfReviewTargets(t *testing.T) {
	req := RatingRequest{Photos: []string{"jpeg", "room"}, Excerpt: "水饺皮厚，馄饨不错。", Targets: []string{"环境", "服务"}}
	got, err := req.parse(`{"dishes":[{"name":"水饺","image":1,"bbox":[10,20,400,600],"score":2,"comment":"皮厚"},{"name":"馄饨","image":1,"bbox":[510,20,900,600],"score":4,"comment":"不错"}],"roomImage":2,"reviews":[{"name":"服务","target":2,"score":3,"comment":"一般"}]}`)
	if err != nil || len(got) != 4 || got[0].Type != "environment" || got[0].Image != 2 || got[1].Name != "水饺" || got[2].Name != "馄饨" || got[3].Target != 2 {
		t.Fatal(got, err)
	}
}

func TestRatingWrittenNameResolvesBeforeDeduplication(t *testing.T) {
	req := RatingRequest{Photos: []string{"first", "later"}, Excerpt: "点了桂花拿铁和冰拿铁。前者很好，给4星。后者太淡。"}
	got, err := req.parse(`{"dishes":[
 {"name":"拿铁","writtenName":"桂花拿铁","image":1,"bbox":[0,0,420,550],"score":4,"comment":"很好"},
 {"name":"拿铁","writtenName":"冰拿铁","image":1,"bbox":[450,30,900,580],"score":2,"comment":"太淡"},
 {"name":"咖啡","writtenName":"桂花拿铁","image":2,"bbox":[10,10,600,810],"score":3},
 {"name":"蛋糕","writtenName":"焦糖千层","image":2,"bbox":[670,20,995,580],"comment":"太淡","score":2}
 ],"reviews":[],"roomImage":0}`)
	if err != nil || len(got) != 3 || got[0].Name != "桂花拿铁" || got[1].Name != "冰拿铁" || got[0].Score == nil || *got[0].Score != 4 || got[1].Comment != "太淡" || got[2].Name != "蛋糕" || got[2].Score != nil || got[2].Comment != "" {
		t.Fatalf("ratings=%v err=%v", got, err)
	}
}
func TestRatingNoTextDoesNotTrustWrittenName(t *testing.T) {
	req := RatingRequest{Photos: []string{"photo"}}
	rows, err := req.parse(`{"dishes":[{"name":"馄饨","writtenName":"虾肉馄饨","image":1,"bbox":[20,30,400,500],"comment":"鲜","score":5}],"roomImage":0}`)
	if err != nil || len(rows) != 1 || rows[0].Name != "馄饨" || rows[0].Score != nil || rows[0].Comment != "" {
		t.Fatal(rows, err)
	}
}

func TestRatingExplicitlyUnmatchedPhotoHasNoBorrowedReview(t *testing.T) {
	req := RatingRequest{Photos: []string{"one"}, Excerpt: "甜点还没上。米粉太辣了。"}
	rows, err := req.parse(`{"dishes":[{"name":"甜点","writtenName":"","image":1,"bbox":[5,4,385,300],"comment":"太辣了","score":1}],"roomImage":0}`)
	if err != nil || len(rows) != 1 || rows[0].Name != "甜点" || len(rows[0].Box) != 4 || rows[0].Score != nil || rows[0].Comment != "" {
		t.Fatal(rows, err)
	}
}

func TestRatingCoverAndReviewAreIndependent(t *testing.T) {
	req := RatingRequest{Photos: []string{"partial", "full", "far"}, Excerpt: "卷饼很好，给4星"}
	got, err := req.parse(`{"roomImage":"bad","dishes":[
 {"name":"卷饼","image":1,"bbox":[10,20,1000,905],"comment":"很好","score":4},
 {"name":"卷饼","image":2,"bbox":[150,200,540,600]},
 {"name":"卷饼","image":3,"bbox":[150,200,355,485]}
 ]}`)
	if err != nil || len(got) != 1 || got[0].Image != 2 || got[0].Comment != "很好" || got[0].Score == nil || *got[0].Score != 4 {
		t.Fatal(got, err)
	}
}

func TestRatingLongUnicodeReviewRetainsFirst240Characters(t *testing.T) {
	text := strings.Repeat("🍜", 241)
	got, err := (RatingRequest{Excerpt: text, Targets: []string{"口味"}}).parse(`{"reviews":[{"target":1,"score":0,"comment":"` + text + `"}]}`)
	if err != nil || len(got) != 1 || got[0].Comment != strings.Repeat("🍜", 240) || got[0].Score == nil || *got[0].Score != 0 {
		t.Fatal(got, err)
	}
}

func TestRatingAvoidsBorrowingAnotherDishInSameEntry(t *testing.T) {
	req := RatingRequest{Photos: []string{"one"}, Excerpt: "馄饨太咸，葱油拌面很香。"}
	got, err := req.parse(`{"dishes":[
 {"name":"馄饨","writtenName":"葱油拌面","image":1,"bbox":[5,5,415,500],"comment":"很香","score":4.5},
 {"name":"拌面","writtenName":"葱油拌面","image":1,"bbox":[500,5,995,500],"comment":"很香","score":4.5}
 ]}`)
	if err != nil || len(got) != 2 || got[0].Name != "馄饨" || got[0].Score != nil || got[0].Comment != "" ||
		got[1].Name != "葱油拌面" || got[1].Comment != "很香" || got[1].Score == nil || *got[1].Score != 4.5 {
		t.Fatal(got, err)
	}
}

func TestRatingUnmatchedPhotoRequiresAnchoredOriginalQuote(t *testing.T) {
	req := RatingRequest{Photos: []string{"one"}, Excerpt: "馄饨太咸，拌面很香。"}
	got, err := req.parse(`{"dishes":[
 {"name":"馄饨","writtenName":"","image":1,"bbox":[5,5,415,500],"comment":"馄饨太咸","score":2},
 {"name":"拌面","writtenName":"","image":1,"bbox":[500,5,995,500],"comment":"拌面太咸","score":2}
 ]}`)
	if err != nil || len(got) != 2 || got[0].Score == nil || got[0].Comment != "馄饨太咸" || got[1].Score != nil || got[1].Comment != "" {
		t.Fatal(got, err)
	}
}
