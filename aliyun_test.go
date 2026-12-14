package main

import (
	"testing"

	"github.com/alibabacloud-go/tea/tea"
)

// TestSameRecordValue pins the "no change" detection that keeps the router's
// fixed-interval polling from triggering pointless alidns writes.
func TestSameRecordValue(t *testing.T) {
	cases := []struct {
		name     string
		rtype    string
		oldValue string
		newValue string
		want     bool
	}{
		{"A 相同", "A", "1.2.3.4", "1.2.3.4", true},
		{"A 带空格", "A", " 1.2.3.4 ", "1.2.3.4", true},
		{"A 不同", "A", "1.2.3.4", "1.2.3.5", false},
		{"AAAA 压缩与展开等价", "AAAA", "2001:db8::1", "2001:0db8:0000:0000:0000:0000:0000:0001", true},
		{"AAAA 大小写等价", "AAAA", "2001:DB8::1", "2001:db8::1", true},
		{"AAAA 不同", "AAAA", "2001:db8::1", "2001:db8::2", false},
		{"CNAME 忽略大小写与末尾点", "CNAME", "Example.COM.", "example.com", true},
		{"CNAME 不同", "CNAME", "a.example.com", "b.example.com", false},
		{"TXT 忽略引号", "TXT", `"hello"`, "hello", true},
		{"TXT 不同", "TXT", "hello", "world", false},
		{"非法 IP 退化为字符串比较", "A", "not-an-ip", "not-an-ip", true},
	}
	for _, c := range cases {
		if got := sameRecordValue(c.rtype, c.oldValue, c.newValue); got != c.want {
			t.Errorf("%s: sameRecordValue(%q,%q,%q) = %v, 期望 %v",
				c.name, c.rtype, c.oldValue, c.newValue, got, c.want)
		}
	}
}

// TestFQDNFor pins the zone+rr join: alidns rejects a bare host record
// ("home") with InvalidDomainName.Format, so the zone must be appended.
func TestFQDNFor(t *testing.T) {
	cases := []struct{ domain, rr, want string }{
		{"example.com", "home", "home.example.com"},
		{"example.com", "@", "example.com"},
		{"example.com.", "chr", "chr.example.com"},
		{"ddns.example.com", "www", "www.ddns.example.com"},
		{"example.com", "ipv6.chr", "ipv6.chr.example.com"},
	}
	for _, c := range cases {
		if got := fqdnFor(c.domain, c.rr); got != c.want {
			t.Errorf("fqdnFor(%q,%q) = %q, 期望 %q", c.domain, c.rr, got, c.want)
		}
	}
}

// TestPickRecord covers the "chr owns both A and AAAA" situation: picking the
// wrong row would write an IPv4 address into the AAAA record.
func TestPickRecord(t *testing.T) {
	rec := func(rr, rtype, value, line, status string) *dnsRecord {
		return &dnsRecord{
			RR:     tea.String(rr),
			Type:   tea.String(rtype),
			Value:  tea.String(value),
			Line:   tea.String(line),
			Status: tea.String(status),
		}
	}

	// AAAA 排在前面,请求 A 时必须跳过它
	recs := []*dnsRecord{
		rec("chr", "AAAA", "2001:db8::1", "default", "ENABLE"),
		rec("chr", "A", "203.0.113.10", "default", "ENABLE"),
	}
	if got := pickRecord(recs, "chr", "A"); got == nil || tea.StringValue(got.Value) != "203.0.113.10" {
		t.Errorf("pickRecord(A) 选错记录: %v", got)
	}
	if got := pickRecord(recs, "chr", "AAAA"); got == nil || tea.StringValue(got.Value) != "2001:db8::1" {
		t.Errorf("pickRecord(AAAA) 选错记录: %v", got)
	}

	// 多线路同名同类型: 优先 default 且 ENABLE
	recs = []*dnsRecord{
		rec("www", "A", "1.1.1.1", "ct", "ENABLE"),
		rec("www", "A", "2.2.2.2", "default", "DISABLE"),
		rec("www", "A", "3.3.3.3", "default", "ENABLE"),
	}
	if got := pickRecord(recs, "www", "A"); got == nil || tea.StringValue(got.Value) != "3.3.3.3" {
		t.Errorf("多线路时未优先 default+ENABLE: %v", got)
	}

	// 主机记录对不上时返回 nil,宁可报错也不改错记录
	if got := pickRecord(recs, "home", "A"); got != nil {
		t.Errorf("主机记录不匹配时应返回 nil,得到 %v", got)
	}
}

// TestRRMatches covers apex records, which alidns may return as "@" or empty.
func TestRRMatches(t *testing.T) {
	cases := []struct {
		got, want string
		expect    bool
	}{
		{"home", "home", true},
		{"HOME", "home", true},
		{"@", "@", true},
		{"", "@", true},
		{"@", "", true},
		{"home", "@", false},
		{"www", "home", false},
	}
	for _, c := range cases {
		if got := rrMatches(c.got, c.want); got != c.expect {
			t.Errorf("rrMatches(%q,%q) = %v, 期望 %v", c.got, c.want, got, c.expect)
		}
	}
}
