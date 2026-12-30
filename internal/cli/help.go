package cli

import "slices"

// helpTopic reports whether the arguments ask for help, and about what.
func helpTopic(args []string) (string, bool) {
	if len(args) > 0 && args[0] == "help" {
		if len(args) == 1 {
			return "", true
		}
		return args[1], true
	}
	if !slices.ContainsFunc(args, func(a string) bool { return a == "--help" || a == "-help" || a == "-h" || a == "--h" }) {
		return "", false
	}
	if args[0] == "policy" || args[0] == "relations" {
		return args[0], true
	}
	return "", true
}

var helpTexts = map[string]string{"": helpMain, "policy": helpPolicy, "relations": helpRelations, "safety": helpSafety, "flags": helpFlags}

const helpMain = `rowpull copies one row, and everything it needs, out of MySQL. It masks personal data.

  rowpull orders:48213         copy order 48213 into orders-48213.sql

First tell it where the data is:
  export ROWPULL_DSN='user:password@tcp(host:3306)/database'

The first time it asks if this is the right database, and what to hide. Enter hides
everything personal or unclear. The answers are saved in rowpull.json.

Examples:
  rowpull orders                           pick one of the highest ids
  rowpull init orders:48213                change what is hidden
  rowpull orders:48213 --load              put it into your local database
  rowpull orders:48213 --dry-run           only show what would be copied and masked
  rowpull 'order_items:order_id=1,line_no=2'   composite key: name every key column

Most used flags:
  --load           Load into the database in ROWPULL_LOCAL_DSN, this machine only
  --out FILE       Write to this file. Without it: a file, or stdout in a pipe
  --dry-run        Write nothing
  --depth N        Levels of children to follow (default 2)
  --verbose        More detail

More help:
  rowpull help policy       masks, rules, rowpull.json, checks for CI
  rowpull help relations    links that have no foreign key
  rowpull help safety       what is checked, what the servers see, what --load does
  rowpull help flags        all flags and commands
`

const helpFlags = `Commands:
  rowpull <seed>                       export one row and what belongs to it
  rowpull init [seed]                  only decide, and export nothing. Not needed before
                                       an export. Without a seed it is about all tables.
                                       If all is decided, it lists the decisions with a
                                       tick for each real value, and you can change them.
                                       Without a terminal it writes suggestions and exits.
  rowpull policy check                 fail unless every column is decided (for CI)
  rowpull policy init --policy FILE    add undecided columns to a separate policy file
  rowpull relations suggest            print possible relations and a draft
  rowpull update --check               look for a new version, and install nothing
  rowpull --version                    print the version

Seed:
  orders:48213                      table with a one column key
  orders                            pick from the highest ids, on a terminal only
  order_items:order_id=1,line_no=2  composite key: name every key column, any order
                                    write a comma in a value as \, and a backslash as \\
  files:0xCAFE                      binary key, given as hex. A UUID in BINARY(16) is
                                    0x and its 32 digits without dashes

What is collected:
  Parents   Rows that a collected row references. Always followed, no limit.
  Children  Rows that reference the seed, then their children, up to --depth.
            Children of rows that were only reached as a parent are not followed.

Flags of an export:
  --dsn string         user:password@tcp(host:port)/database
                       Default: the ROWPULL_DSN environment variable. Prefer the
                       variable, because other users can see command arguments.
  --policy string      Policy file to use instead of the policy in rowpull.json
  --relations string   Relations file to use instead of the relations in rowpull.json
  --unsafe-no-mask     Export the original data without any masking
  --out string         Output file, replaced only on success. A file that rowpull
                       has not written is never replaced.
  --dry-run            Print tables, row counts, reasons and masks. Write no SQL.
                       Fail if the export would be refused.
  --depth int          Levels of children to follow, 0 for none (default 2)
  --max-children int   Most children per relation for each parent row (default 100)
  --strict-relations   Fail instead of warn when a column of the slice, or a column
                       that seems to refer to it, looks like an undeclared relation.
                       Also when no table fits a column such as batch_id
  --load               Load into the local database in ROWPULL_LOCAL_DSN
  --existing string    With --load, for rows whose key is there already:
                       skip keeps the local row, replace overwrites it
  --yes                With --load, do not ask. Needed without a terminal.
  --allow-same-server  With --load, allow another database on the MySQL server of the
                       source. Only for a source on this machine. --yes does not imply it.
  --allow-other-database
                       Use a database that rowpull.json does not list, this once. It also
                       works with init, policy and relations. --yes does not imply it.
  --verbose            Print the details of each check, and small notes

On a terminal rowpull asks with menus and uses colour. NO_COLOR turns colour off, and
TERM=dumb gives numbered questions. Without a terminal it never asks, and it refuses what
nobody has decided.

Exit codes: 0 success, 1 failure, 2 wrong usage.
`

const helpPolicy = `rowpull.json holds one decision for each column, and the relations. It has no data
and no password, so commit it. rowpull looks for it in the current directory and its
parents, up to the root of the git repository.

  {
    "version": 1,
    "databases": ["shop", "shop_staging"],
    "source_env": "ROWPULL_DSN",
    "local_env": "ROWPULL_LOCAL_DSN",
    "relations": {},
    "columns": {
      "created_at": "keep"
    },
    "tables": {
      "users": {
        "id": "keep",
        "email": "email",
        "last_seen_at": {"action": "date_shift", "max_days": 90},
        "country": {"action": "fixed", "value": "XX"},
        "notes": "review"
      }
    }
  }
Only "version" and "tables" are needed. source_env and local_env are NAMES of
environment variables. "relations" is explained in 'rowpull help relations'.

"databases" lists the NAMES of the source databases that the decisions are for. rowpull
adds the name when it creates the file. If the connected database is not in the list, it
asks before it reads a row, and without a terminal it stops. --allow-other-database uses
the database once. The server is not compared, so two databases with the same name look
alike. A file without "databases" works without this check. rowpull adds the name when it
saves new decisions on a terminal, and 'rowpull init' always adds it.
With several projects, give each its own variable: "source_env": "SHOP_DSN".

A separate file with only "version", "columns" and "tables" works with --policy. It
replaces the whole policy of rowpull.json. The two are never mixed. The relations
still come from rowpull.json, unless --relations replaces them in the same way.

Decisions:
  keep            reviewed, exported as it is
  review          undecided, blocks every slice that contains the table
  email           u...@example.test
  person_name     two invented words
  phone           +999 and digits, a country code that nobody has
  street_address  a number and an invented street
  redact          [redacted], {} for JSON, no bytes for BLOB and BINARY
  hash            opaque text, number or bytes that fit the column. BINARY and
                  VARBINARY keep their length.
  ip              an IP address that nobody has: IPv4 from 240.0.0.0/4, IPv6 from
                  2001:db8::/32. For text of 15 or more characters, and for 4 or
                  16 bytes. What is no address becomes an IPv4 address.
  uuid            a valid UUID (version 4), for text of 32 or more characters and
                  for 16 bytes. Dashes and upper case stay as in the original.
                  Any other non-empty value also becomes a UUID, so a broken
                  UUID or a ULID does not stay one. For a ULID column use hash,
                  the result is opaque text and not a valid ULID.
  null            NULL
  fixed           the given value (binary as 0x...)
  date_shift      moved by 1 to max_days whole days (180 if not given). All dates
                  with the same max_days move by the same number of days in the
                  same direction, so their order and the time between them stay
                  right. The price: the time of day is real, and who knows one real
                  date can work out all others. Not for dates of birth: use null
                  or fixed. A date at the end of what its type can hold stops
                  there, and 0000-00-00 stays.

  Equal values get equal masks within one run. NULL and empty text stay as they
  are. Columns tied together by keys or by the relations file need the same
  decision: keep, hash, uuid, ip, email or phone. 'rowpull init' never changes an existing entry.

  If two masks are equal by chance in a unique column, the export stops and names the
  index. Run it again for new values, or use another mask.

  Kept without a question: a currency code of up to 3 letters, and names and codes in
  tables called countries, currencies, languages, timezones or locales, unless such a
  table also has a column about people.

  A new number, fixed list or link needs no question, unless its name looks personal. On a
  terminal the next export or 'rowpull init' saves its decision and names the column.
  Elsewhere it blocks.

  A column that looks personal and is kept gives a warning at every export, because older
  versions kept some of them without a question. If the real values are wanted, say so:
    "phone1": {"action": "keep", "personal": true}
  rowpull writes this when you tick such a column, or answer no when 'rowpull init' offers
  to hide it. It also accepts personal values that the value check has found, see
  'rowpull help safety'. It can stand next to "allow_leftovers", and new columns never inherit it.

  "columns" is optional. It holds rules: one decision for a column name in every
  table that is listed under "tables".
  - The entry of a table always wins.
  - A keep rule does not cover a column that 'rowpull init' would mask, or whose
    type differs from the others. Such a column needs its own entry. "personal" on the
    rule does not change that.
  - A new table is not covered. On a terminal the next export asks about it. Elsewhere it
    blocks until 'rowpull init' has listed it and printed which columns the rules decide.
  - A new column in a listed table is covered at once if it fits a rule.
  'rowpull init' writes one review rule for a name that is undecided in several
  tables. 'policy check' prints how many columns each rule covers.

For CI: 'rowpull policy check' fails while a column is undecided. It only warns about
dates of birth with date_shift, and about personal columns with keep, which older versions
chose. 'rowpull init' on a terminal offers to change them.
`

const helpSafety = `Leftover check: before anything is written, rowpull searches all values of the
output for originals of masked columns, also inside JSON. If a column holds one,
nothing is exported, and --dry-run fails as well. Mask that column too. If the
match is harmless, accept it for this one column, in "tables" only:
  "slug": {"action": "keep", "allow_leftovers": true}
'policy check' lists the columns that do so.
- It finds whole values, in any case and with other punctuation. Phone numbers
  are compared by digits, UUIDs with or without dashes and as 16 bytes.
- It does not look for single names, short text, numbers under 8 digits, dates
  and encrypted values. They are equal by chance too often, or unreadable. With
  --verbose an export prints how many there were, --dry-run prints them for each column.
- It misses other spellings, parts of a value, and base64 or URL encoded text.
  It does not replace your review.

Value check: rowpull also looks at the values of all kept columns, whatever their
names are. An email address, card number, IBAN, Aadhaar number, PAN or UPI id stops the
export, and --dry-run fails as well. Mask the column. If the real values are wanted or
harmless, accept that for the column, and it is not looked at again:
  "support_mail": {"action": "keep", "personal": true}
- Numbers that are only as long as a phone number give a warning, because an order
  number can look the same. The same entry stops it.
- An Aadhaar number without spaces also gives only a warning if it is the only one in
  the column. One phone number in ten has the same form.
- A column with "allow_leftovers" gives a warning and does not stop the export.
  Reserved addresses, such as those at example.com or server.internal, do not count.
- A GST number counts as a PAN, because it contains one.
- It cannot recognise names of people, street addresses or passwords, and knows only
  common UPI handles. If more than half of the similar numbers in a column have a wrong
  check digit, the others give a warning, or count as chance if they are few.

Both checks run on your machine and send nothing. They are off with --unsafe-no-mask.

A warning is printed for values that Laravel has encrypted. The application
fails when it decrypts a masked one, so use null.

ROWPULL_MASK_KEY  Optional secret of at least 32 bytes. It makes masks equal
                  across runs. Without it every run uses a new random key.
                  Whoever has the key can test guesses against the masks.

Masked output is pseudonymised, not anonymous: kept columns and the links
between rows can still identify people. So can hidden dates: they all move by the
same number of days, and the time of day is real. One known date gives the others away.

--load:
  It writes only to 127.0.0.1, ::1, localhost or a local socket.
  That does not prove that the database is on this machine. A local port AND a local
  socket can both lead to a remote server: through an SSH tunnel, kubectl port-forward,
  or a cloud database proxy such as the Cloud SQL Auth Proxy. So rowpull also asks both
  servers for their server_uuid:
  - The server of the source is refused, whatever the database is called. If your source
    really is a MySQL on this machine, add --allow-same-server. The source database
    itself is always refused, and so is the server of a source that is not local.
  - Any other server is accepted, also a remote one behind a tunnel, for example staging
    or a replica. rowpull cannot see that. It prints the name of the server and asks.
    Read it. --yes skips this question, so use it only with a DSN that you trust.
  It needs the tables to exist, and never creates, empties or drops one. It loads in one
  transaction. After a failure its rows are rolled back. The next automatic ids can be
  higher, and what your triggers wrote to tables without transactions stays. MySQL shows
  triggers only to users with the TRIGGER privilege, so the warning can miss some. If the
  connection breaks during the commit, rowpull says that the result is not known.
  If rows with the same key exist, it stops unless you choose skip or replace. It refuses
  a choice that would leave a reference to a changed value, for the foreign keys of the
  local database and the relations in rowpull.json. It does not look at foreign keys in
  other local databases, at relations that nobody declared, or at copies of a value.

What the source server sees:
  Statements can end up in the general or slow query log of the server. rowpull
  never sends original values of masked columns in order to mask or check them.
  Three kinds of original values are still sent:
  - The seed, as you typed it.
  - Keys. Rows are looked up by the values of columns that a relation uses, on
    both sides, also if the policy masks these columns.
  - Kept columns that share one CHECK constraint, generated column or indexed
    expression with a masked column. MySQL needs both to check the masked row.
  Masked values are sent for these checks and for unique indexes.

Update check: on a terminal, a released rowpull asks github.com for its latest version, at
most once a day. It sends nothing about you or your database, but GitHub sees your IP
address, as for any visit. It never installs anything. Scripts and CI do not ask. To
switch it off, set ROWPULL_NO_UPDATE_CHECK=1.

The source is only read, in one consistent snapshot. Status and warnings go to stderr.
`

const helpRelations = `Laravel polymorphic relations and plain id columns are invisible to MySQL. The first
export finds likely ones, checks them against the data and shows them. Press d to see the
list. They are followed only after you confirm, and stored under "relations" in
rowpull.json, or in a separate file for --relations, which replaces them:
  {
    "foreign_keys": [
      {"table": "audit_logs", "columns": ["actor_id"],
       "references": {"table": "users", "columns": ["id"]}}
    ],
    "polymorphic": [
      {"table": "comments", "type_column": "commentable_type",
       "id_column": "commentable_id",
       "types": {"App\\Models\\Order": "orders"}}
    ],
    "ignore": [
      {"table": "users", "columns": ["legacy_id"]}
    ]
  }

  An export warns about columns that look like relations, such as user_id or
  created_by, but are neither declared nor ignored. It is a guess from names and
  is never followed. It also warns about a value in a column such as batch_id or
  order_ref if no table fits, but not about ids of other systems, such as stripe_id.
  Without a table of customers, customer_id is taken for a link to users, and shown
  as a guess. "ignore" marks columns that were reviewed and are no
  relations. Tables that share only a phone, an email or a username are mentioned
  too, and an entry under "foreign_keys" makes rowpull follow them.
  To get a draft of a separate file, then edit it:
    rowpull relations suggest > draft.json
  The list goes to stderr. The draft contains the relations that are declared already.
  Type names are read from the data and
  printed only if they look like class or alias names.
`
