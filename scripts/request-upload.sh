#!/bin/sh
set -eu

curl --fail-with-body \
  --request POST \
  --header 'Content-Type: application/json' \
  --data '{"order_id":"ord-1042","product_id":"sku-88","asset_name":"packing-slip.pdf","content_type":"application/pdf","size_bytes":24000,"checkout":"paid","fulfillment":"packing","receipt":"issued","customer_order_update":"pending"}' \
  http://localhost:8080/asset-upload
