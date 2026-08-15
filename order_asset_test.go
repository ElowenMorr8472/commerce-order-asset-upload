package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDecideUpload(t *testing.T) {
	base := assetRequest{
		OrderID:             "ord-1042",
		ProductID:           "sku-88",
		AssetName:           "packing-slip.pdf",
		ContentType:         "application/pdf",
		SizeBytes:           24000,
		Checkout:            "paid",
		Fulfillment:         "packing",
		Receipt:             "issued",
		CustomerOrderUpdate: "pending",
	}
	tests := []struct {
		name   string
		input  assetRequest
		allow  bool
		reason string
		key    string
	}{
		{name: "ready order gets scoped key", input: base, allow: true, reason: "asset upload approved", key: "products/sku-88/orders/ord-1042/packing-slip.pdf"},
		{name: "unpaid checkout is rejected", input: withCheckout(base, "open"), reason: "checkout must be paid"},
		{name: "completed customer update is rejected", input: withCustomerUpdate(base, "sent"), reason: "customer order update must be pending"},
		{name: "oversize asset is rejected", input: withSize(base, 10<<20+1), reason: "size_bytes must be between 1 and 10485760"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := decideUpload(tt.input)
			if got.Allowed != tt.allow || got.Reason != tt.reason || got.Key != tt.key {
				t.Fatalf("decideUpload() = %+v", got)
			}
		})
	}
}

func TestDeleteBucket(t *testing.T) {
	var method, path, idempotencyKey string
	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		path = r.URL.EscapedPath()
		idempotencyKey = r.Header.Get("Idempotency-Key")
		body, _ = io.ReadAll(r.Body)
		_ = json.NewEncoder(w).Encode(envelope{OK: true})
	}))
	defer server.Close()

	client := newInfraiClient("test-key")
	client.baseURL = server.URL
	if err := client.deleteBucket(context.Background(), "assets/preview"); err != nil {
		t.Fatalf("deleteBucket() error = %v", err)
	}
	if method != http.MethodDelete || path != "/v1/storage/bucket/delete/assets%2Fpreview" {
		t.Fatalf("request = %s %s", method, path)
	}
	if idempotencyKey != "bucket-delete:assets/preview" {
		t.Fatalf("Idempotency-Key = %q", idempotencyKey)
	}
	if len(body) != 0 {
		t.Fatalf("body = %q, want empty", body)
	}
}

func withCheckout(in assetRequest, value string) assetRequest {
	in.Checkout = value
	return in
}

func withCustomerUpdate(in assetRequest, value string) assetRequest {
	in.CustomerOrderUpdate = value
	return in
}

func withSize(in assetRequest, value int64) assetRequest {
	in.SizeBytes = value
	return in
}
