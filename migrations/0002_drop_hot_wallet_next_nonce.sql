-- Drop unused next_nonce column from hot_wallets
-- BitGo manages nonces internally; this service delegates nonce management to custody provider

ALTER TABLE "hot_wallets" DROP COLUMN IF EXISTS "next_nonce";
