-- Create "error_log" table
CREATE TABLE "error_log" ("id" bigint NOT NULL GENERATED ALWAYS AS IDENTITY, "restaurant_id" uuid NOT NULL, "source" text NOT NULL, "code" text NOT NULL, "message" text NOT NULL, "robot_id" uuid NULL, "trip_id" uuid NULL, "order_id" uuid NULL, "created_at" timestamptz NOT NULL DEFAULT now(), PRIMARY KEY ("id"), CONSTRAINT "error_log_restaurant_id_fkey" FOREIGN KEY ("restaurant_id") REFERENCES "restaurants" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION, CONSTRAINT "error_log_source_check" CHECK (source = ANY (ARRAY['robot'::text, 'trip'::text, 'server'::text])));
-- Create index "error_log_restaurant_idx" to table: "error_log"
CREATE INDEX "error_log_restaurant_idx" ON "error_log" ("restaurant_id", "id");
