-- Fake data for rowpull. Every person, address and payment is invented.
SET NAMES utf8mb4;
SET @old_fk = @@SESSION.foreign_key_checks, @old_mode = @@SESSION.sql_mode, @old_tz = @@SESSION.time_zone;
SET foreign_key_checks = 0, sql_mode = 'NO_AUTO_VALUE_ON_ZERO', time_zone = '+00:00';
SET SESSION cte_max_recursion_depth = 20000;

-- The main slice: order 48213.
-- Created at least 40 days apart, and as far from the c_date below: created_at moves by up
-- to 30 days, and must never become the real date of another row.
INSERT INTO users (id, name, email, default_address_id, created_at) VALUES
  (501, 'Asha Example', 'asha@example.test', 701, '2024-01-01 00:00:00'),
  (502, 'Ravi Example', 'ravi@example.test', 710, '2024-04-10 00:00:00'),
  (503, 'Mina Example', 'mina@example.test', NULL, '2024-05-20 00:00:00'),
  (504, 'Omar Example', 'omar@example.test', NULL, '2024-06-29 00:00:00'),
  (505, 'Lena Example', 'lena@example.test', NULL, '2024-08-08 00:00:00'),
  (506, 'Gift Example', 'gift@example.test', NULL, '2024-09-17 00:00:00');
UPDATE users SET
  phone = CONCAT('+1 555 0100 ', id),
  -- 400 days apart: a shifted date can then never be the real date of another user.
  date_of_birth = DATE_ADD('1971-03-07', INTERVAL (id - 500) * 400 DAY),
  last_ip = CONCAT('203.0.113.', id - 400),
  api_token = CONCAT('tok_fake_', id, '_abcdefghijklmnop'),
  support_notes = CONCAT('Private note about ', name, ': it''s "sensitive" \\ 😀')
  WHERE id <= 505;
INSERT INTO addresses (id, user_id, line1, city) VALUES
  (701, 501, '1 Sample Street', 'Testville'),
  (702, 501, '2 Sample Street', 'Testville'),
  (703, 501, '3 Unused Street', 'Testville'),
  (710, 502, '10 Sample Street', 'Mocktown');

-- 90 and 91 point at each other, 92 points at itself.
INSERT INTO categories (id, parent_id, name) VALUES
  (1, NULL, 'All'), (10, 1, 'Clothes'), (12, 10, 'Shirts'), (13, 10, 'Shoes'), (20, 1, 'Home'),
  (90, 91, 'Loop A'), (91, 90, 'Loop B'), (92, 92, 'Self');
INSERT INTO products (id, category_id, sku, name, price, specs) VALUES
  (301, 12, 'SHIRT-1', 'Plain shirt', 19.99, '{"sizes": ["S", "M"], "note": "it''s \\"soft\\""}'),
  (302, 12, 'SHIRT-2', 'Striped shirt', 24.50, NULL),
  (303, 20, 'LAMP-1', 'Desk lamp', 45.00, '{}'),
  (304, 13, 'SHOE-1', 'Not ordered shoe', 60.00, NULL),
  (390, 90, 'LOOP-1', 'Product in a category loop', 1.00, NULL),
  (392, 92, 'LOOP-2', 'Product in a self category', 1.00, NULL);
INSERT INTO product_variants (product_id, variant_code, label) VALUES
  (301, 'RED', 'Red'), (301, 'BLUE', 'Blue, not ordered'), (303, 'L', 'Large'), (303, 'S', 'Small, not ordered');
INSERT INTO coupons (code, percent_off) VALUES ('WELCOME10', 10), ('UNUSED', 50);

-- The coupon case differs on purpose: the foreign key matches by collation.
INSERT INTO orders (id, user_id, shipping_address_id, coupon_code, subtotal, tax, placed_at) VALUES
  (48213, 501, 702, 'welcome10', 109.48, 10.95, '2024-05-01 10:11:12.123456'),
  (48214, 501, 703, NULL, 10.00, 1.00, '2024-05-02 00:00:00'),
  (48300, 506, 701, NULL, 20.00, 2.00, '2024-05-03 00:00:00'),
  (48400, 506, NULL, NULL, 1.00, 0.00, '2024-05-04 00:00:00');
INSERT INTO order_items (order_id, line_no, product_id, variant_code, quantity, unit_price) VALUES
  (48213, 1, 301, 'RED', 2, 19.99), (48213, 2, 302, NULL, 1, 24.50), (48213, 3, 303, 'L', 1, 45.00),
  (48214, 1, 304, NULL, 1, 10.00), (48300, 1, 301, 'BLUE', 1, 20.00),
  (48400, 1, 390, NULL, 1, 1.00), (48400, 2, 392, NULL, 1, 1.00);
INSERT INTO payments (id, order_id, amount, status) VALUES
  (900, 48213, 20.43, 'failed'), (901, 48213, 120.43, 'paid'), (902, 48214, 11.00, 'paid');
INSERT INTO refunds (id, payment_id, approved_by, amount) VALUES (950, 901, 502, 5.00), (951, 902, 505, 1.00);
INSERT INTO shipments (id, order_id, carrier) VALUES (800, 48213, 'Pretend Post'), (801, 48214, 'Pretend Post');
INSERT INTO shipment_items (shipment_id, order_id, line_no) VALUES (800, 48213, 1), (800, 48213, 2), (801, 48214, 1);
INSERT INTO comments (id, commentable_type, commentable_id, user_id, body) VALUES
  (1001, 'App\\Models\\Order', 48213, 501, 'Please leave it at the door 🚪'),
  (1002, 'App\\Models\\Order', 48213, 503, 'Noted; it''s "fine" \\o/'),
  (1003, 'App\\Models\\Product', 301, 506, 'A product comment, not part of the order slice'),
  (1004, 'App\\Models\\Order', 48214, 506, 'Another order'),
  (1005, 'App\\Models\\Comment', 1001, 504, 'A reply to a comment'),
  (1006, 'App\\Models\\Invoice', 77, 501, 'This type is not mapped');
INSERT INTO order_events (order_id, event, happened_at) VALUES
  (48213, 'created', '2024-05-01 10:11:12'), (48213, 'viewed', '2024-05-01 11:00:00'),
  (48213, 'viewed', '2024-05-01 11:00:00'), (48213, 'paid', '2024-05-01 12:00:00'),
  (48214, 'created', '2024-05-02 00:00:00');
INSERT INTO audit_logs (id, order_ref, actor_id, action) VALUES
  (1, 48213, 505, 'order.approve'), (2, 48213, 501, 'order.view'), (3, 48214, 506, 'order.view'),
  (4, NULL, 501, 'login'), (5, 99999999, 501, 'order.deleted');

INSERT INTO type_samples VALUES
  (1, 48213, -9223372036854775808, 18446744073709551615,
   -12345678901234567890123456789012345.123456789012345678901234567890,
   0.1, 1.7976931348623157e308, b'1', b'1000000001', b'1111111111111111111111111111111111111111111111111111111111111111',
   1, 2024, '2024-02-29', '-838:59:58.999999', '9999-12-31 23:59:59.999999', '2024-03-31 01:30:00.654321',
   'pad', 'quote '' double " back \\ slash \\'' end', 'café', 'line1\nline2\r\n\ttab 😀 नमस्ते -- ; /* x */',
   'b''c', 'x,z', '{"k": "v\\\\ \\"q\\" 😀", "n": 18446744073709551615, "a": [1, null, true, 1.5]}',
   x'0001020300000000', x'00FF27225C0A0D1A', x'0089504E470D0A1A0A27225CFFFE', ST_GeomFromText('POINT(1.5 -2.25)'),
   'reserved', 'tick', DEFAULT),
  (2, 48213, 0, 0, 0, 16777216, 0.30000000000000004, b'0', b'0', b'0',
   0, 0000, '0000-00-00', '00:00:00', '0000-00-00 00:00:00', '0000-00-00 00:00:00',
   '', '', '', '', 'a', '', '[]', x'', x'', x'', NULL, '', '', DEFAULT),
  (3, 48213, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL,
   NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, DEFAULT),
  (18446744073709551615, NULL, 1, 9007199254740993, 0.000000000000000000000000000001, 3.4028235e38, -5e-324,
   b'1', b'1', b'1', 1, 1901, '2023-01-00', '838:59:59', '2024-10-27 01:30:00.000001', '1970-01-01 00:00:01.000000',
   ' lead', 'trail  ', 'x', REPEAT('é', 5000), 'd,e', 'x,y,z', '"NULL"', x'FFFFFFFFFFFFFFFF', x'5C', REPEAT(x'00FF', 5000),
   ST_GeomFromText('POINT(1 2)', 4326), 'NULL', 'null', DEFAULT),
  (18446744073709551614, NULL, 2, 9007199254740992, 1, 1, 1, b'1', b'1', b'1', 1, 2155, '2024-01-01', '01:02:03',
   '2024-01-01 00:00:00', '2038-01-19 03:14:07.999999', 'n', 'n', 'n', 'n', 'a', 'x', 'null', x'01', x'01', x'01',
   NULL, 'n', 'n', DEFAULT);

-- Unrelated rows. If traversal leaks, these make the slice explode.
INSERT INTO users (id, name, email, created_at)
  WITH RECURSIVE n (i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 2000)
  SELECT 10000 + i, CONCAT('Noise ', i), CONCAT('noise', i, '@example.test'), '2024-01-01' FROM n;
INSERT INTO addresses (id, user_id, line1, city)
  WITH RECURSIVE n (i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 2000)
  SELECT 10000 + i, 10000 + i, CONCAT(i, ' Noise Road'), 'Noiseville' FROM n;
INSERT INTO products (id, category_id, sku, name, price)
  WITH RECURSIVE n (i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 500)
  SELECT 10000 + i, IF(i % 2, 12, 20), CONCAT('NOISE-', i), CONCAT('Noise product ', i), i FROM n;
-- 300 of these orders belong to user 501, the owner of the main order.
INSERT INTO orders (id, user_id, coupon_code, subtotal, tax, placed_at)
  WITH RECURSIVE n (i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 5000)
  SELECT 100000 + i, IF(i <= 300, 501, 10001 + i % 2000), IF(i % 3, NULL, 'WELCOME10'), i, 1, '2024-06-01' FROM n;
INSERT INTO order_items (order_id, line_no, product_id, variant_code, quantity, unit_price)
  WITH RECURSIVE n (i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 5000)
  SELECT 100000 + i, 1, IF(i % 2, 301, 10001 + i % 500), IF(i % 2, 'RED', NULL), 1, 5 FROM n;
INSERT INTO comments (commentable_type, commentable_id, user_id, body)
  WITH RECURSIVE n (i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 2000)
  SELECT IF(i % 2, 'App\\Models\\Product', 'App\\Models\\Order'), IF(i % 2, 301, 100000 + i), 10000 + i, 'noise' FROM n;
INSERT INTO order_events (order_id, event, happened_at)
  WITH RECURSIVE n (i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 2000)
  SELECT 100000 + i, 'noise', '2024-06-01' FROM n;

SET foreign_key_checks = @old_fk, sql_mode = @old_mode, time_zone = @old_tz;
