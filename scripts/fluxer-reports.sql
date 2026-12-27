-- SPDX-License-Identifier: AGPL-3.0-only
-- Run with psql -XAtqw -v ON_ERROR_STOP=1 and access to the restricted view.
BEGIN READ ONLY;
SET LOCAL statement_timeout = '5s';
WITH pending AS MATERIALIZED (
  SELECT first_report_id::text AS receipt, pending_reports AS reports, queue,
         row_number() OVER (ORDER BY CASE queue WHEN 'urgent' THEN 0
           WHEN 'review' THEN 1 ELSE 2 END, first_report_id) AS rank
  FROM public.openpak_pending_message_reports
)
SELECT json_build_object('at',now(),'total',count(*),'items',
  coalesce(json_agg(json_build_object('receipt',receipt,'reports',reports,
    'queue',queue) ORDER BY rank) FILTER (WHERE rank <= 50),'[]'::json))
FROM pending;
COMMIT;
