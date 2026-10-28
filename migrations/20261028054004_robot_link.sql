-- Modify "devices" table
ALTER TABLE "devices" DROP CONSTRAINT "devices_kind_check", ADD CONSTRAINT "devices_kind_check" CHECK (kind = ANY (ARRAY['guest_screen'::text, 'robot_link'::text]));
-- Modify "robots" table
ALTER TABLE "robots" DROP CONSTRAINT "robots_driver_check", ADD CONSTRAINT "robots_driver_check" CHECK (driver = ANY (ARRAY['fake'::text, 'autoxing_local'::text, 'autoxing_link'::text]));
