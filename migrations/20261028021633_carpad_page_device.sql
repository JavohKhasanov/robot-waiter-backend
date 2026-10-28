-- Modify "devices" table
ALTER TABLE "devices" DROP CONSTRAINT "devices_kind_check", ADD CONSTRAINT "devices_kind_check" CHECK (kind = ANY (ARRAY['guest_screen'::text, 'carpad_page'::text]));
