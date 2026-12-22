# rowpull

[![test](https://github.com/itsumeshp/rowpull/actions/workflows/test.yml/badge.svg)](https://github.com/itsumeshp/rowpull/actions/workflows/test.yml)

Copy one MySQL row, and everything it needs, to your local database. Personal data is masked first.

```bash
rowpull --policy policy.json --out slice.sql orders:48213
```

A customer reports a bug in order 48213. Your local data is fake, so you can't reproduce it. A full production dump is large and full of personal data. rowpull gives you that order with its customer, items, products and payments, and nothing else.

> **Status: early.** Tested only on MySQL 8.4, with a made-up shop database and the schemas of two Laravel apps (Monica and BookStack). Read [Limits](#limits) before you point it at real data.

## How it works

1. **Collect.** Start at your row. Follow its children down to a limit, then follow every parent, so no reference is left broken.
2. **Check.** Stop unless every column in those tables has a reviewed decision.
3. **Mask.** Replace the columns you chose. Equal values get equal masks, so joins still work.
4. **Write.** Produce one SQL file that loads into an empty copy of your schema.

In the test shop, one order out of about 5,000 becomes 40 rows from 16 tables. The customer's 301 other orders stay behind.

## Install

Download a file for Linux, macOS or Windows from the [releases page](https://github.com/itsumeshp/rowpull/releases) and unpack it. `checksums.txt` lets you verify the download.

Or build it with Go 1.23.4 or newer:

```bash
go install github.com/itsumeshp/rowpull/cmd/rowpull@latest
```

## Use it

Connect with a user that can only read, and use a replica if you have one.

```bash
export ROWPULL_DSN='reader:password@tcp(127.0.0.1:3306)/shop'

# 1. Write a policy with suggestions, then review it by hand
rowpull policy init --policy policy.json

# 2. Check that nothing is undecided. Useful in CI when the schema changes
rowpull policy check --policy policy.json

# 3. See what would be copied and masked
rowpull --dry-run --policy policy.json orders:48213

# 4. Export, then load into an empty copy of your schema
rowpull --policy policy.json --out slice.sql orders:48213
mysql my_empty_copy < slice.sql
```

A policy gives every column a decision:

```json
{
  "version": 1,
  "tables": {
    "users": {
      "id": "keep",
      "name": "person_name",
      "email": "email",
      "notes": "review"
    }
  }
}
```

`review` means undecided, and it blocks the export.

Names that repeat, such as `created_at`, need only one decision. `policy init` collects them in a `columns` section:

```json
{
  "version": 1,
  "columns": { "created_at": "keep", "updated_at": "keep" },
  "tables": { "orders": { "id": "keep" } }
}
```

- An entry of a table always wins over a rule.
- A `keep` rule skips columns that look sensitive or have another type. They need their own entry.
- A new table blocks the export until you run `policy init` again. Check what it prints.

Before it writes anything, rowpull searches the output for values that the policy masks somewhere else, for example a customer's email inside a kept JSON column. If it finds one, it names the column and exports nothing. Mask that column too, or accept a harmless match for that column only:

```json
"slug": { "action": "keep", "allow_leftovers": true }
```

The check finds exact copies only. A name that is partial or spelled differently is missed, and single names, short values and dates are not searched. It does not replace your review.

Run `rowpull --help` for all masks and options.

## Relations without a foreign key

Laravel polymorphic relations and plain id columns are invisible to MySQL. Without them a slice can be incomplete. rowpull warns when it sees such columns, but it never follows a guess. Let it write a draft, then check and edit it:

```bash
rowpull relations suggest > relations.json
```

Pass the file to every command with `--relations relations.json`:

```json
{
  "polymorphic": [
    {
      "table": "comments",
      "type_column": "commentable_type",
      "id_column": "commentable_id",
      "types": { "App\\Models\\Order": "orders" }
    }
  ],
  "ignore": [{ "table": "users", "columns": ["legacy_id"] }]
}
```

`ignore` marks columns that you checked and that are no relations. Use `--strict-relations` in CI to turn the warning into an error.

## Limits

- **Masked is not anonymous.** Kept columns, ids and links between rows can still identify people.
- **`keep` means copied as it is.** An email typed inside a kept text column is exported, unless the same email is masked in another column of the slice.
- **Suggestions are only a start.** They come from English column names. Review every line.
- **Relation warnings are guesses.** They come from column names, so some relations are missed. No warning does not prove that a slice is complete.
- **MySQL 8 only.** MySQL 5.7 and MariaDB are untested and probably fail.
- **Memory.** The whole slice is held in memory.
- **Decimals inside JSON** can change form, for example `1.10` to `1.1`.
- **The source server's query log** can contain the seed you type, key values used to find related rows, and a few kept values used in load checks. Other masked originals are not sent back. See "What the source server sees" in `rowpull --help`.
- **Stable masks can change after a MySQL upgrade.** This matters only if you set `ROWPULL_MASK_KEY` to get the same masks in every run.

## Other tools

- [Jailer](https://github.com/Wisser/Jailer) is mature, supports many databases and has a desktop app. Choose it if you need more control than rowpull gives.
- [Greenmask](https://github.com/GreenmaskIO/greenmask) is a strong choice for PostgreSQL.

rowpull aims to be the small one: one command, MySQL first, and no export until you have reviewed the columns.

## Develop

Needs Go and Docker. All test data is fake.

```bash
make up      # MySQL on 127.0.0.1:33306
make test
make down
```

## License

[Apache-2.0](LICENSE)
