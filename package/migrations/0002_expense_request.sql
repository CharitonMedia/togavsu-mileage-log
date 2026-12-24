-- Saving a trip as an expense writes down what is about to be sent to the core before it
-- is sent. If the core's answer is lost, the next save finds the expense the core already
-- made from these values instead of making a second one.
--   expense_request      the exact body sent to the core's createExpense, and the rate used
--   expense_request_key  the Idempotency-Key of that request, new for each fresh attempt
-- Both are set together and cleared together. One core expense belongs to one trip.
ALTER TABLE trips ADD COLUMN expense_request JSONB NULL;
ALTER TABLE trips ADD COLUMN expense_request_key TEXT NULL;
ALTER TABLE trips ADD CONSTRAINT trips_expense_request_pair CHECK ((expense_request IS NULL) = (expense_request_key IS NULL));
CREATE UNIQUE INDEX trips_expense_id ON trips (expense_id) WHERE expense_id IS NOT NULL;
