-- +goose Up
-- Image and video objects keep an aspect through every resize (US-009): the
-- natural size of their media, or their size when created. Every other kind
-- has none. Existing image and video objects keep the aspect of their current
-- size, the size they were created or last placed at.
ALTER TABLE canvas_objects ADD COLUMN aspect_width integer, ADD COLUMN aspect_height integer;
UPDATE canvas_objects SET aspect_width = width, aspect_height = height WHERE kind IN ('image', 'video');
ALTER TABLE canvas_objects ADD CONSTRAINT canvas_objects_aspect_check CHECK (CASE
    WHEN kind IN ('image', 'video') THEN aspect_width IS NOT NULL AND aspect_height IS NOT NULL
        AND aspect_width BETWEEN 1 AND 32768 AND aspect_height BETWEEN 1 AND 32768
    ELSE aspect_width IS NULL AND aspect_height IS NULL
END);

-- +goose Down
-- Only the aspects go; re-applying derives them again from the sizes.
ALTER TABLE canvas_objects DROP CONSTRAINT canvas_objects_aspect_check;
ALTER TABLE canvas_objects DROP COLUMN aspect_width, DROP COLUMN aspect_height;
