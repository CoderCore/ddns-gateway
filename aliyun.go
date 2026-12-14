package main

import (
	"errors"
	"fmt"
	"net"
	"strings"

	alidns "github.com/alibabacloud-go/alidns-20150109/v4/client"
	openapi "github.com/alibabacloud-go/darabonba-openapi/v2/client"
	"github.com/alibabacloud-go/tea/tea"
)

// AliDNS wraps the alidns 2015-01-09 OpenAPI. Only the capabilities this
// service needs (find a record by domain+rr+type, update its value) are
// exposed.
type AliDNS struct {
	client *alidns.Client
}

func newAliDNS(ak, sk, endpoint string) (*AliDNS, error) {
	cfg := &openapi.Config{
		AccessKeyId:     tea.String(ak),
		AccessKeySecret: tea.String(sk),
		Endpoint:        tea.String(endpoint),
		// Without an explicit timeout a stuck alidns connection makes the
		// handler hang until the upstream proxy gives up (the 504 the router
		// used to see). Fail fast instead.
		ConnectTimeout: tea.Int(5 * 1000),
		ReadTimeout:    tea.Int(15 * 1000),
	}
	c, err := alidns.NewClient(cfg)
	if err != nil {
		return nil, err
	}
	return &AliDNS{client: c}, nil
}

// UpdateResult describes the outcome of an Update call.
type UpdateResult struct {
	RecordID string
	Domain   string
	RR       string
	Type     string
	// Value is the value that should be in DNS after this call.
	Value string
	// OldValue is the value found in DNS before this call.
	OldValue string
	// Changed reports whether the alidns Update API was actually called.
	// false means the record already pointed at Value and nothing was written.
	Changed bool
}

// Update makes the record (domain, rr, type) point at value.
//
// It first reads the current record and compares it with the desired value:
// when they are already equal the alidns write API is skipped entirely and
// Changed is false. This makes the endpoint idempotent, so a router that
// polls on a fixed schedule doesn't hammer the API (and doesn't trip over
// upstream timeouts) while its IP is unchanged.
//
// The domain must already be hosted on Aliyun DNS; if no matching record
// exists an error is returned — the operator adds the record once in the
// console.
func (a *AliDNS) Update(domain, rr, rtype, value string) (*UpdateResult, error) {
	found, err := a.findRecord(domain, rr, rtype)
	if err != nil {
		return nil, err
	}
	if found == nil {
		return nil, fmt.Errorf("在域名 %s 下找不到 %s %s 的记录,请先在阿里云控制台添加", domain, rtype, rr)
	}

	recordID := tea.StringValue(found.RecordId)
	oldValue := tea.StringValue(found.Value)
	res := &UpdateResult{
		RecordID: recordID,
		Domain:   domain,
		RR:       rr,
		Type:     rtype,
		Value:    value,
		OldValue: oldValue,
		Changed:  false,
	}
	if sameRecordValue(rtype, oldValue, value) {
		return res, nil
	}

	if _, err := a.client.UpdateDomainRecord(&alidns.UpdateDomainRecordRequest{
		RecordId: tea.String(recordID),
		// alidns requires RR explicitly on update ("@ for apex, never empty")
		RR:    tea.String(rr),
		Type:  tea.String(rtype),
		Value: tea.String(value),
	}); err != nil {
		return nil, fmt.Errorf("更新记录失败: %s", apiErr(err))
	}
	res.Changed = true
	return res, nil
}

// dnsRecord is the record shape returned by DescribeSubDomainRecords.
type dnsRecord = alidns.DescribeSubDomainRecordsResponseBodyDomainRecordsRecord

// fqdnFor turns a zone + host record into the fully qualified name that
// DescribeSubDomainRecords expects:
//
//	rr=home, domain=example.com -> home.example.com
//	rr=@,    domain=example.com -> example.com   (apex)
//
// Passing a bare host record ("home") is rejected by alidns with
// InvalidDomainName.Format, so the zone must always be appended.
func fqdnFor(domain, rr string) string {
	domain = strings.TrimSuffix(strings.TrimSpace(domain), ".")
	rr = strings.TrimSpace(rr)
	if rr == "" || rr == "@" || strings.EqualFold(rr, domain) {
		return domain
	}
	return rr + "." + domain
}

// findRecord asks alidns for exactly the records of (fqdn, type).
//
// DescribeSubDomainRecords filters server-side by host record, so this is one
// small request whatever the zone holds — unlike DescribeDomainRecords, which
// streams the zone's records page by page and could miss a record that sits
// beyond the first page.
func (a *AliDNS) findRecord(domain, rr, rtype string) (*dnsRecord, error) {
	const pageSize int64 = 100
	fqdn := fqdnFor(domain, rr)
	var candidates []*dnsRecord

	for page := int64(1); ; page++ {
		resp, err := a.client.DescribeSubDomainRecords(&alidns.DescribeSubDomainRecordsRequest{
			DomainName: tea.String(strings.TrimSuffix(domain, ".")),
			SubDomain:  tea.String(fqdn),
			Type:       tea.String(rtype),
			PageNumber: tea.Int64(page),
			PageSize:   tea.Int64(pageSize),
		})
		if err != nil {
			return nil, fmt.Errorf("查询记录失败: %s", apiErr(err))
		}
		if resp.Body == nil || resp.Body.DomainRecords == nil {
			return nil, nil
		}
		recs := resp.Body.DomainRecords.Record
		candidates = append(candidates, recs...)
		if int64(len(recs)) < pageSize || page*pageSize >= tea.Int64Value(resp.Body.TotalCount) {
			break
		}
	}
	return pickRecord(candidates, rr, rtype), nil
}

// pickRecord chooses the record to update out of the ones alidns returned.
//
// The API already filters by host record and type, but the check is repeated
// here on purpose: a name like "chr" can own both an A and an AAAA row, and
// writing a v4 address into the AAAA row (or vice versa) would break the
// name. When several rows of the same type exist (multi-line / weighted
// records) the default line that is actually enabled wins.
func pickRecord(recs []*dnsRecord, rr, rtype string) *dnsRecord {
	var best *dnsRecord
	bestScore := -1
	for _, rec := range recs {
		if !rrMatches(tea.StringValue(rec.RR), rr) || !strings.EqualFold(tea.StringValue(rec.Type), rtype) {
			continue
		}
		score := 0
		if strings.EqualFold(tea.StringValue(rec.Line), "default") {
			score += 2
		}
		if strings.EqualFold(tea.StringValue(rec.Status), "ENABLE") {
			score++
		}
		if score > bestScore {
			best, bestScore = rec, score
		}
	}
	return best
}

// rrMatches compares the host record returned by the API with the requested
// one. The apex may come back as "@" or as an empty host record.
func rrMatches(got, want string) bool {
	got, want = strings.TrimSpace(got), strings.TrimSpace(want)
	if strings.EqualFold(got, want) {
		return true
	}
	if want == "@" || want == "" {
		return got == "@" || got == ""
	}
	return false
}

// sameRecordValue reports whether the record already holds the desired value.
// IP records are compared as parsed addresses so that "1.2.3.4" == "1.2.3.4 "
// and IPv6 forms differing only in case/compression ("2001:DB8::1" vs
// "2001:db8:0:0::1") are recognised as unchanged; hostnames ignore case and
// a trailing dot.
func sameRecordValue(rtype, oldValue, newValue string) bool {
	oldValue = strings.TrimSpace(oldValue)
	newValue = strings.TrimSpace(newValue)

	switch rtype {
	case "A", "AAAA":
		oldIP, newIP := net.ParseIP(oldValue), net.ParseIP(newValue)
		if oldIP != nil && newIP != nil {
			return oldIP.Equal(newIP)
		}
	case "CNAME":
		norm := func(s string) string {
			return strings.TrimSuffix(strings.ToLower(s), ".")
		}
		return norm(oldValue) == norm(newValue)
	case "TXT":
		norm := func(s string) string {
			return strings.Trim(strings.TrimSpace(s), `"`)
		}
		return norm(oldValue) == norm(newValue)
	}
	return oldValue == newValue
}

// apiErr extracts the human-readable message from the SDK's TeaException,
// falling back to the raw error string.
func apiErr(err error) string {
	var te *tea.SDKError
	if errors.As(err, &te) && te.Message != nil {
		return *te.Message
	}
	return err.Error()
}
