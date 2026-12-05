package main

import (
	"reflect"
	"testing"
)

func TestSplitShares(t *testing.T) {
	cases := []struct {
		total, me int64
		weights   []int64
		want      []int64
	}{
		{3000, 0, []int64{1}, []int64{3000}},                // just one person, full amount
		{3000, 1, []int64{1}, []int64{1500}},                // me + 1, half each
		{3000, 1, []int64{1, 1}, []int64{1000, 1000}},       // three ways
		{1000, 1, []int64{1, 1}, []int64{333, 333}},         // payer absorbs the extra yen
		{1000, 0, []int64{1, 1, 1}, []int64{334, 333, 333}}, // leftover handed out, sums to total
		{6000, 1, []int64{2, 3}, []int64{2000, 3000}},       // weights 1:2:3
		{1001, 0, []int64{1, 2}, []int64{334, 667}},         // largest remainder goes to weight 2
	}
	for _, c := range cases {
		got := splitShares(c.total, c.me, c.weights)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("splitShares(%d, %d, %v) = %v, want %v", c.total, c.me, c.weights, got, c.want)
		}
		if c.me == 0 {
			var sum int64
			for _, s := range got {
				sum += s
			}
			if sum != c.total {
				t.Errorf("shares %v don't add up to %d", got, c.total)
			}
		}
	}
}

func TestYenStr(t *testing.T) {
	for in, want := range map[int64]string{5: "¥5", 1000: "¥1,000", 1234567: "¥1,234,567"} {
		if got := yenStr(in); got != want {
			t.Errorf("yenStr(%d) = %q, want %q", in, got, want)
		}
	}
}
