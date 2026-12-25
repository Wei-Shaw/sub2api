-- Add 8K image pricing tier column on groups.
ALTER TABLE groups ADD COLUMN IF NOT EXISTS image_price_8k DECIMAL(20,8);

COMMENT ON COLUMN groups.image_price_8k IS '8K 分辨率图片生成单价 (USD)';
