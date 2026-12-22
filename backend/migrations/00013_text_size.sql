-- +goose Up
-- Text objects have a whole font size from 12 to 200 px (US-008); every other
-- kind has none. Existing text takes 48, the size it rendered at before sizes
-- existed. Text content and size live only in this row.
ALTER TABLE canvas_objects ADD COLUMN text_size smallint;
UPDATE canvas_objects SET text_size = 48 WHERE kind = 'text';
ALTER TABLE canvas_objects ADD CONSTRAINT canvas_objects_text_size_check CHECK (CASE
    WHEN kind = 'text' THEN text_size IS NOT NULL AND text_size BETWEEN 12 AND 200
    ELSE text_size IS NULL
END);

-- A text edit reaches the realtime actor through the outbox (CTRL-CONS-01).
ALTER TABLE canvas_outbox DROP CONSTRAINT canvas_outbox_kind_check;
ALTER TABLE canvas_outbox ADD CONSTRAINT canvas_outbox_kind_check
    CHECK (kind IN ('set_dimensions', 'create_object', 'set_content', 'set_text', 'set_transform', 'delete_object', 'media_usage'));

-- +goose Down
-- Rolling back would lose the text edit records, so it is refused while any
-- exist. The sizes may go: re-applying sets every text back to 48.
-- +goose StatementBegin
DO $$
DECLARE
    stored bigint;
BEGIN
    SELECT count(*) INTO stored FROM canvas_outbox WHERE kind = 'set_text';
    IF stored > 0 THEN
        RAISE EXCEPTION '00013_text_size down refused: % text edit record(s) would be lost', stored;
    END IF;
END
$$;
-- +goose StatementEnd
ALTER TABLE canvas_outbox DROP CONSTRAINT canvas_outbox_kind_check;
ALTER TABLE canvas_outbox ADD CONSTRAINT canvas_outbox_kind_check
    CHECK (kind IN ('set_dimensions', 'create_object', 'set_content', 'set_transform', 'delete_object', 'media_usage'));
ALTER TABLE canvas_objects DROP CONSTRAINT canvas_objects_text_size_check;
ALTER TABLE canvas_objects DROP COLUMN text_size;
