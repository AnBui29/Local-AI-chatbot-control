package store

import "testing"

func TestLabelStatsCountsMultiTagCustomers(t *testing.T) {
	labels := []CustomerLabel{
		{Code: "vip", Name: "VIP"},
		{Code: "returning", Name: "Khách cũ"},
		{Code: "empty", Name: "Chưa dùng"},
	}
	customers := []AnalyticsCustomer{
		{LabelCodes: []string{"vip"}, PurchasedAt: "2026-10-01T00:00:00+00:00"},
		{LabelCodes: []string{"vip", "returning"}},
		{LabelCodes: []string{"returning"}, PurchasedAt: "2026-10-02T00:00:00+00:00"},
		{LabelCodes: []string{"vip", "vip"}},
		{LabelCodes: []string{}},
	}
	stats := labelStats(customers, labels)
	if len(stats) != 2 {
		t.Fatalf("label stats = %#v, want only labels with customers", stats)
	}
	byCode := map[string]AnalyticsLabelStat{}
	for _, stat := range stats {
		byCode[stat.Code] = stat
	}
	vip := byCode["vip"]
	if vip.Customers != 3 || vip.Purchased != 1 {
		t.Fatalf("vip stat = %#v", vip)
	}
	if vip.ConversionRate < 33.3 || vip.ConversionRate > 33.4 {
		t.Fatalf("vip conversion = %f", vip.ConversionRate)
	}
	returning := byCode["returning"]
	if returning.Customers != 2 || returning.Purchased != 1 {
		t.Fatalf("returning stat = %#v", returning)
	}
	if stats[0].Customers < stats[1].Customers {
		t.Fatalf("stats must be sorted by customers desc: %#v", stats)
	}
}
