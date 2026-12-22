-- Fake shop schema for rowpull. Load it into an empty database.
SET @old_fk = @@SESSION.foreign_key_checks, foreign_key_checks = 0;

CREATE TABLE users (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  name VARCHAR(100) NOT NULL,
  email VARCHAR(190) NOT NULL UNIQUE,
  default_address_id BIGINT UNSIGNED NULL,
  phone VARCHAR(20) NULL,
  date_of_birth DATE NULL,
  last_ip VARCHAR(45) NULL,
  api_token CHAR(40) NULL UNIQUE,
  support_notes TEXT NULL,
  created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
  CONSTRAINT users_default_address_fk FOREIGN KEY (default_address_id) REFERENCES addresses (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- users and addresses form a genuine circular foreign key.
CREATE TABLE addresses (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  user_id BIGINT UNSIGNED NOT NULL,
  line1 VARCHAR(190) NOT NULL,
  city VARCHAR(100) NOT NULL,
  CONSTRAINT addresses_user_fk FOREIGN KEY (user_id) REFERENCES users (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE categories (
  id INT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  parent_id INT NULL,
  name VARCHAR(100) NOT NULL,
  CONSTRAINT categories_parent_fk FOREIGN KEY (parent_id) REFERENCES categories (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE products (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  category_id INT NOT NULL,
  sku VARCHAR(40) NOT NULL UNIQUE,
  name VARCHAR(190) NOT NULL,
  price DECIMAL(12,2) NOT NULL,
  specs JSON NULL,
  CONSTRAINT products_category_fk FOREIGN KEY (category_id) REFERENCES categories (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE product_variants (
  product_id BIGINT UNSIGNED NOT NULL,
  variant_code VARCHAR(20) NOT NULL,
  label VARCHAR(100) NOT NULL,
  PRIMARY KEY (product_id, variant_code),
  CONSTRAINT variants_product_fk FOREIGN KEY (product_id) REFERENCES products (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE coupons (
  code VARCHAR(40) NOT NULL PRIMARY KEY,
  percent_off TINYINT UNSIGNED NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE orders (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  user_id BIGINT UNSIGNED NOT NULL,
  shipping_address_id BIGINT UNSIGNED NULL,
  coupon_code VARCHAR(40) NULL,
  subtotal DECIMAL(12,2) NOT NULL,
  tax DECIMAL(12,2) NOT NULL,
  total DECIMAL(12,2) GENERATED ALWAYS AS (subtotal + tax) STORED,
  placed_at DATETIME(6) NOT NULL,
  CONSTRAINT orders_user_fk FOREIGN KEY (user_id) REFERENCES users (id),
  CONSTRAINT orders_address_fk FOREIGN KEY (shipping_address_id) REFERENCES addresses (id),
  CONSTRAINT orders_coupon_fk FOREIGN KEY (coupon_code) REFERENCES coupons (code)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE order_items (
  order_id BIGINT UNSIGNED NOT NULL,
  line_no INT NOT NULL,
  product_id BIGINT UNSIGNED NOT NULL,
  variant_code VARCHAR(20) NULL,
  quantity INT NOT NULL,
  unit_price DECIMAL(12,2) NOT NULL,
  line_total DECIMAL(14,2) GENERATED ALWAYS AS (quantity * unit_price) VIRTUAL,
  PRIMARY KEY (order_id, line_no),
  CONSTRAINT items_order_fk FOREIGN KEY (order_id) REFERENCES orders (id),
  CONSTRAINT items_product_fk FOREIGN KEY (product_id) REFERENCES products (id),
  CONSTRAINT items_variant_fk FOREIGN KEY (product_id, variant_code)
    REFERENCES product_variants (product_id, variant_code)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE payments (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  order_id BIGINT UNSIGNED NOT NULL,
  amount DECIMAL(12,2) NOT NULL,
  status ENUM('pending','paid','failed') NOT NULL,
  CONSTRAINT payments_order_fk FOREIGN KEY (order_id) REFERENCES orders (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE refunds (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  payment_id BIGINT UNSIGNED NOT NULL,
  approved_by BIGINT UNSIGNED NOT NULL,
  amount DECIMAL(12,2) NOT NULL,
  CONSTRAINT refunds_payment_fk FOREIGN KEY (payment_id) REFERENCES payments (id),
  CONSTRAINT refunds_approver_fk FOREIGN KEY (approved_by) REFERENCES users (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE shipments (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  order_id BIGINT UNSIGNED NOT NULL,
  carrier VARCHAR(40) NOT NULL,
  CONSTRAINT shipments_order_fk FOREIGN KEY (order_id) REFERENCES orders (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE shipment_items (
  shipment_id BIGINT UNSIGNED NOT NULL,
  order_id BIGINT UNSIGNED NOT NULL,
  line_no INT NOT NULL,
  PRIMARY KEY (shipment_id, line_no),
  CONSTRAINT shipment_items_shipment_fk FOREIGN KEY (shipment_id) REFERENCES shipments (id),
  CONSTRAINT shipment_items_line_fk FOREIGN KEY (order_id, line_no)
    REFERENCES order_items (order_id, line_no)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- Laravel style polymorphic relation: no foreign key on commentable_id.
CREATE TABLE comments (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  commentable_type VARCHAR(190) NOT NULL,
  commentable_id BIGINT UNSIGNED NOT NULL,
  user_id BIGINT UNSIGNED NOT NULL,
  body TEXT NOT NULL,
  KEY comments_commentable (commentable_type, commentable_id),
  CONSTRAINT comments_user_fk FOREIGN KEY (user_id) REFERENCES users (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- No primary key and no unique key. Exact duplicate rows are allowed.
CREATE TABLE order_events (
  order_id BIGINT UNSIGNED NOT NULL,
  event VARCHAR(40) NOT NULL,
  happened_at DATETIME NOT NULL,
  CONSTRAINT events_order_fk FOREIGN KEY (order_id) REFERENCES orders (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- Plain references that the database does not know about.
CREATE TABLE audit_logs (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  order_ref BIGINT UNSIGNED NULL,
  actor_id BIGINT UNSIGNED NULL,
  action VARCHAR(100) NOT NULL,
  KEY audit_order (order_ref)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE type_samples (
  id BIGINT UNSIGNED NOT NULL PRIMARY KEY,
  order_id BIGINT UNSIGNED NULL,
  c_big BIGINT NULL,
  c_ubig BIGINT UNSIGNED NULL,
  c_dec DECIMAL(65,30) NULL,
  c_float FLOAT NULL,
  c_double DOUBLE NULL,
  c_bit1 BIT(1) NULL,
  c_bit10 BIT(10) NULL,
  c_bit64 BIT(64) NULL,
  c_bool TINYINT(1) NULL,
  c_year YEAR NULL,
  c_date DATE NULL,
  c_time TIME(6) NULL,
  c_datetime DATETIME(6) NULL,
  c_timestamp TIMESTAMP(6) NULL,
  c_char CHAR(10) NULL,
  c_varchar VARCHAR(255) NULL,
  c_latin1 VARCHAR(100) CHARACTER SET latin1 NULL,
  c_text LONGTEXT NULL,
  c_enum ENUM('a','b''c','d,e') NULL,
  c_set SET('x','y','z') NULL,
  c_json JSON NULL,
  c_binary BINARY(8) NULL,
  c_varbinary VARBINARY(255) NULL,
  c_blob LONGBLOB NULL,
  c_point POINT NULL,
  `select` VARCHAR(20) NULL,
  `we``ird name` VARCHAR(20) NULL,
  c_gen VARCHAR(300) GENERATED ALWAYS AS (CONCAT('g:', c_varchar)) VIRTUAL,
  CONSTRAINT samples_order_fk FOREIGN KEY (order_id) REFERENCES orders (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

SET foreign_key_checks = @old_fk;
