package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const infraiBaseURL = "https://api.infrai.cc"

type envelope struct {
	OK       bool            `json:"ok"`
	Data     json.RawMessage `json:"data"`
	Error    *apiError       `json:"error"`
	Metadata json.RawMessage `json:"metadata"`
}

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint"`
}

func (e *apiError) Error() string {
	message := e.Message
	if e.Hint != "" {
		message = e.Hint
	}
	if e.Code == "" {
		return message
	}
	return e.Code + ": " + message
}

type infraiClient struct {
	baseURL string
	apiKey  string
	http    *http.Client
	sleep   func(context.Context, time.Duration) error
}

func newInfraiClient(apiKey string) *infraiClient {
	return &infraiClient{
		baseURL: infraiBaseURL,
		apiKey:  apiKey,
		http:    &http.Client{Timeout: 15 * time.Second},
		sleep: func(ctx context.Context, delay time.Duration) error {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
				return nil
			}
		},
	}
}

func (c *infraiClient) call(ctx context.Context, method, path string, body any, idempotencyKey string, out any) error {
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}

	for attempt := 0; attempt < 4; attempt++ {
		req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if idempotencyKey != "" {
			req.Header.Set("Idempotency-Key", idempotencyKey)
		}

		resp, err := c.http.Do(req)
		if err != nil {
			return err
		}
		if resp.StatusCode == http.StatusTooManyRequests && attempt < 3 {
			delay := retryDelay(resp.Header.Get("Retry-After"), attempt)
			resp.Body.Close()
			if err := c.sleep(ctx, delay); err != nil {
				return err
			}
			continue
		}

		var env envelope
		err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&env)
		resp.Body.Close()
		if err != nil {
			return fmt.Errorf("decode Infrai response: %w", err)
		}
		if !env.OK {
			if env.Error != nil {
				return env.Error
			}
			return fmt.Errorf("Infrai request returned HTTP %d", resp.StatusCode)
		}
		if out == nil || len(env.Data) == 0 || string(env.Data) == "null" {
			return nil
		}
		return json.Unmarshal(env.Data, out)
	}
	return errors.New("retry budget exhausted")
}

func retryDelay(header string, attempt int) time.Duration {
	if seconds, err := strconv.Atoi(strings.TrimSpace(header)); err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second
	}
	return time.Duration(1<<attempt) * 250 * time.Millisecond
}

func (c *infraiClient) createBucket(ctx context.Context, name string) error {
	body := struct {
		Name string `json:"name"`
	}{Name: name}
	return c.call(ctx, http.MethodPost, "/v1/storage/bucket/create", body, "bucket:"+name, nil)
}

func (c *infraiClient) deleteBucket(ctx context.Context, name string) error {
	path := "/v1/storage/bucket/delete/" + url.PathEscape(name)
	return c.call(ctx, http.MethodDelete, path, nil, "bucket-delete:"+name, nil)
}

type presignBody struct {
	Op             string `json:"op"`
	ExpiresSeconds int    `json:"expires_seconds"`
	ContentType    string `json:"content_type"`
	MaxBytes       int64  `json:"max_bytes"`
	IdempotencyKey string `json:"idempotency_key"`
}

type presignData struct {
	URL    string `json:"url"`
	Method string `json:"method"`
}

func (c *infraiClient) presignPut(ctx context.Context, bucket, key string, body presignBody) (presignData, error) {
	var data presignData
	path := "/v1/storage/object/presign/" + url.PathEscape(bucket) + "/" + url.PathEscape(key)
	err := c.call(ctx, http.MethodPost, path, body, body.IdempotencyKey, &data)
	return data, err
}

type assetRequest struct {
	OrderID             string `json:"order_id"`
	ProductID           string `json:"product_id"`
	AssetName           string `json:"asset_name"`
	ContentType         string `json:"content_type"`
	SizeBytes           int64  `json:"size_bytes"`
	Checkout            string `json:"checkout"`
	Fulfillment         string `json:"fulfillment"`
	Receipt             string `json:"receipt"`
	CustomerOrderUpdate string `json:"customer_order_update"`
}

type uploadDecision struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason"`
	Key     string `json:"key,omitempty"`
}

func decideUpload(in assetRequest) uploadDecision {
	if in.OrderID == "" || in.ProductID == "" || in.AssetName == "" {
		return uploadDecision{Reason: "order_id, product_id, and asset_name are required"}
	}
	if in.Checkout != "paid" {
		return uploadDecision{Reason: "checkout must be paid"}
	}
	if in.Fulfillment != "packing" {
		return uploadDecision{Reason: "fulfillment must be packing"}
	}
	if in.Receipt != "issued" {
		return uploadDecision{Reason: "receipt must be issued"}
	}
	if in.CustomerOrderUpdate != "pending" {
		return uploadDecision{Reason: "customer order update must be pending"}
	}
	if in.ContentType != "image/jpeg" && in.ContentType != "image/png" && in.ContentType != "application/pdf" {
		return uploadDecision{Reason: "content_type must be image/jpeg, image/png, or application/pdf"}
	}
	if in.SizeBytes <= 0 || in.SizeBytes > 10<<20 {
		return uploadDecision{Reason: "size_bytes must be between 1 and 10485760"}
	}
	key := fmt.Sprintf("products/%s/orders/%s/%s", cleanSegment(in.ProductID), cleanSegment(in.OrderID), cleanSegment(in.AssetName))
	return uploadDecision{Allowed: true, Reason: "asset upload approved", Key: key}
}

func cleanSegment(value string) string {
	value = strings.TrimSpace(value)
	value = strings.ReplaceAll(value, "/", "-")
	value = strings.ReplaceAll(value, "\\", "-")
	return value
}

type uploadResponse struct {
	Decision uploadDecision `json:"decision"`
	URL      string         `json:"upload_url,omitempty"`
	Method   string         `json:"method,omitempty"`
}

type uploadService struct {
	client *infraiClient
	bucket string
}

func (s uploadService) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method must be POST", http.StatusMethodNotAllowed)
		return
	}
	var input assetRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		http.Error(w, "invalid JSON request", http.StatusBadRequest)
		return
	}
	decision := decideUpload(input)
	if !decision.Allowed {
		writeJSON(w, http.StatusUnprocessableEntity, uploadResponse{Decision: decision})
		return
	}
	idempotencyKey := "asset:" + input.OrderID + ":" + input.AssetName
	signed, err := s.client.presignPut(r.Context(), s.bucket, decision.Key, presignBody{
		Op:             "put",
		ExpiresSeconds: 600,
		ContentType:    input.ContentType,
		MaxBytes:       input.SizeBytes,
		IdempotencyKey: idempotencyKey,
	})
	if err != nil {
		log.Printf("presign asset: %v", err)
		http.Error(w, "could not prepare upload", http.StatusBadGateway)
		return
	}
	method := signed.Method
	if method == "" {
		method = http.MethodPut
	}
	writeJSON(w, http.StatusOK, uploadResponse{Decision: decision, URL: signed.URL, Method: method})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("encode response: %v", err)
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() (runErr error) {
	apiKey := os.Getenv("INFRAI_API_KEY")
	if apiKey == "" {
		return errors.New("INFRAI_API_KEY is required")
	}
	bucket := os.Getenv("ASSET_BUCKET")
	if bucket == "" {
		bucket = "commerce-order-assets"
	}
	client := newInfraiClient(apiKey)
	if err := client.createBucket(context.Background(), bucket); err != nil {
		return fmt.Errorf("create asset bucket: %w", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := client.deleteBucket(ctx, bucket); err != nil {
			cleanupErr := fmt.Errorf("delete asset bucket %s: %w", bucket, err)
			if runErr == nil {
				runErr = cleanupErr
			} else {
				log.Print(cleanupErr)
			}
		}
	}()

	service := uploadService{client: client, bucket: bucket}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /asset-upload", service.serveHTTP)
	server := &http.Server{Addr: ":8080", Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Printf("shut down asset signer: %v", err)
		}
	}()

	log.Printf("asset signer listening on %s with bucket %s", server.Addr, bucket)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
