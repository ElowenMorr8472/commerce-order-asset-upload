# Sign order asset uploads from one Go binary

```bash
export INFRAI_API_KEY="your-key"
export ASSET_BUCKET="commerce-order-assets"
go run .
```

The binary creates the asset bucket on startup, then serves requests on `:8080`. Infrai gives you the presigned PUT URL through a plain REST call, so the Go service carries no storage SDK. The browser gets a short-lived URL scoped to one order asset, and file bytes never touch the Go process.

## Request an upload

From another shell:

```bash
sh scripts/request-upload.sh
```

The request targets order `ord-1042`, product `sku-88`, a PDF packing slip, and four workflow facts: checkout is `paid`, fulfillment is `packing`, the receipt is `issued`, and the customer order update is `pending`. A normal response approves the decision and hands back a PUT target:

```json
{
  "decision": {
    "allowed": true,
    "reason": "asset upload approved",
    "key": "products/sku-88/orders/ord-1042/packing-slip.pdf"
  },
  "upload_url": "https://signed.example/upload-target",
  "method": "PUT"
}
```

The browser uploads the chosen bytes with `PUT`, the returned URL, and the same content type sent in the signing request.

## The decision boundary

`decideUpload` is the business gate. It signs only while the order sits in the narrow handoff between payment, packing, receipt creation, and customer notification. JPEG, PNG, and PDF up to 10 MiB are accepted. The object key binds product, order, and asset name, so later reconciliation reads cleanly from a CLI listing or storage audit.

Run the table-driven test:

```bash
go test ./...
```

The focused cases assert that the ready order yields `products/sku-88/orders/ord-1042/packing-slip.pdf`; unpaid checkout, an already-sent customer update, and an oversized asset are denied before any signing call.

## Cut over from S3 or R2

1. Deploy the binary with `INFRAI_API_KEY` and a dedicated `ASSET_BUCKET`. Bucket creation is a normal startup setup step.
2. Keep the incumbent signer live while a staging storefront asks URLs from `/asset-upload` and does browser PUTs.
3. Verify content type, max size, object key shape, checkout state, fulfillment state, receipt state, and customer update state in staging.
4. Point the storefront's signing request at this binary. Don't change the browser PUT path; it still uploads straight to the returned URL.
5. Watch approved decisions and signing errors in the first checkout window, then retire the old signing endpoint after its outstanding URLs expire.

One real gotcha is ordering: make the bucket before any object operation. This service does that once at startup, keeping the request path focused on the order decision.

## Roll back

Keep the old signer config around through the observation window. To roll back, restore the storefront's signer base URL to the incumbent endpoint and restart the storefront deployment. Existing signed URLs stay self-contained until expiry; new requests follow the restored signer. Leave the Infrai bucket in place until orders from the cutover window are reconciled, then run the team's normal retention process.

## Request mechanics

Every Infrai request sets its HTTP method and bearer credential explicitly. The client checks the `{ok, data, error, metadata}` envelope and surfaces API errors. A `429` uses `Retry-After` when supplied, otherwise bounded exponential backoff. Bucket creation carries an `Idempotency-Key` header, while presigning carries the stable `idempotency_key` field, so retries refer to the same operation.

The example stops at issuing the URL. Auth of the storefront caller, persistence of order transitions, browser UI, and retention policy belong to the host commerce system.

## Before this ships: Commerce Order Asset Upload

The example above is intentionally minimal. A few things to wire up for real use: The details below apply to Commerce Order Asset Upload.

**Account & key**

**Commerce Order Asset Upload:** Your key comes from the [Infrai console](https://infrai.cc) (Google/GitHub); one key, one bill, no SDK to install for any of it. Full account & top-up guide: https://docs.infrai.cc.

**Commerce Order Asset Upload: Storage**
- **Commerce Order Asset Upload:** Create the bucket with the right ACL/region up front (`POST /v1/storage/bucket/create`); set CORS for browser uploads (`POST /v1/storage/bucket/set_cors`).
- **Commerce Order Asset Upload:** Presigned URLs expire — set the shortest workable lifetime. Persistent objects bill by GB·month; set a TTL/lifecycle so unused blobs are reclaimed.