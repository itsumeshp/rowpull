-- A user that can only read, which is how rowpull should be run.
CREATE USER IF NOT EXISTS 'reader'@'%' IDENTIFIED BY 'reader_throwaway';
GRANT SELECT ON `shop`.* TO 'reader'@'%';
GRANT SELECT ON `rowpull\_test\_%`.* TO 'reader'@'%';
