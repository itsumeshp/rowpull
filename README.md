# rowpull

[![test](https://github.com/itsumeshp/rowpull/actions/workflows/test.yml/badge.svg)](https://github.com/itsumeshp/rowpull/actions/workflows/test.yml)

Copy one MySQL row, and everything it needs, to your local database. Personal data is masked first.

```console
$ rowpull orders:48213

  ROWPULL   shop → orders 48213

  ✓ Found 37 linked rows in 15 tables
    orders 1
    ├─ order_items 3
    + 13 more tables
    also follows 1 link that MySQL does not know

  Personal and unclear data that will be hidden
    users.name   →  Sigase Narupigi
    users.email  →  u2twldtjr6fzw3q56@example.test
    + 33 more columns

  How do you want to continue?
  ❯ Hide everything unclear (safest)
    Hide personal data, keep 1 app setting
    Hide personal data, keep 1 app setting and real dates
    Choose columns myself
    Cancel
```

Press Enter, and `orders-48213.sql` is there. The first time in a project, rowpull also asks if this is the right database.

A customer reports a bug in order 48213. Your local data is fake, so you can't reproduce it. A full production dump is large and full of personal data. rowpull gives you that order with its customer, items, products and payments, and nothing else.

> **Status: early.** Tested only on MySQL 8.4, with a made-up shop database and the schemas of two Laravel apps (Monica and BookStack). Read [Limits](#limits) before you point it at real data.

## How it works

1. **Collect.** Start at your row. Follow its children down to a limit, then follow every parent, so no reference is left broken.
2. **Check.** Stop unless every column in those tables has a decision.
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
export ROWPULL_DSN='reader:password@tcp(db.example.com:3306)/shop'
```

**1. Export a record.**

```bash
rowpull orders:48213              # writes orders-48213.sql
rowpull orders                    # lists the highest ids, and you pick one
rowpull orders:48213 --dry-run    # only shows what would be copied and masked
```

The first time, rowpull asks if this is the right database for this project. Then it shows what it found and asks what to hide:

- **Hide everything unclear.** The safest answer, and the one that Enter picks. Ids, links, numbers, yes/no columns and fixed lists (`ENUM`, `SET`) stay real unless their name looks personal. Hidden dates move by up to 180 days, so their order is lost.
- **Hide personal data, keep app settings.** Also keeps short text that looks like a setting by its name, such as `event_type` or `theme_color`. Your app is more likely to work with the copy. Text can hold anything, so press `d` and read the list first.
- **The same with real dates.** Dates such as `created_at` stay real too. Birth dates stay hidden.
- **Choose columns myself.** A list with ticks. A ticked column is copied with its real value, an unticked one is hidden. App data and everything that does not look personal starts ticked, so look through "Check these". Personal data starts unticked, and each tick there needs a `y`. Space on a heading ticks or unticks its whole group, but never ticks personal data. Tab jumps to the next group. Type a table name to see only its columns, and the headings then act on those. Before anything is saved, you see every column that will be real.

The answer goes into `rowpull.json`. It holds no data and no password, so commit it for your team. Later exports ask nothing. If a table has a new column, rowpull asks about that one.

To change an earlier answer, run `rowpull init orders:48213`. It shows the same list with your saved decisions, and saves nothing before you have seen what changes.

In a pipe or in CI, rowpull never asks. It refuses to export until every column is decided.

**2. Load it into your local database.** The tables must exist, so run your migrations first.

```bash
export ROWPULL_LOCAL_DSN='root:password@tcp(127.0.0.1:3306)/shop_local'
rowpull orders:48213 --load
```

`--load` accepts only a local port or socket, asks before it writes, and never deletes anything. If rows with the same key exist, you choose to keep or replace them.

**A local port or socket can still lead to a remote server**, through an SSH tunnel, `kubectl port-forward` or a cloud database proxy. rowpull refuses the server your data comes from, but it cannot recognise any other remote server. Read the server name it prints before you answer. If your source is itself a MySQL on this machine, add `--allow-same-server`. Details are in `rowpull help safety`.

To see all of this with fake data, run `make up` and `make demo`.

## Several projects

`ROWPULL_DSN` belongs to your terminal, and `rowpull.json` belongs to a folder. After `cd` to another project, the variable still leads to the first database. So give each project its own variables, by name, in its `rowpull.json`:

```json
"databases": ["shop", "shop_staging"],
"source_env": "SHOP_DSN",
"local_env": "SHOP_LOCAL_DSN"
```

```bash
export SHOP_DSN='reader:password@tcp(db.example.com:3306)/shop'
```

rowpull writes `databases` itself. It holds only names, never a host, user or password. If you are connected to a database that is not in the list, rowpull stops before it reads a row. You can cancel, use it once, or add it to the list. In a pipe or in CI it fails, unless you pass `--allow-other-database`.

Only the name is compared. Two servers that both have a database `shop` look the same. A `rowpull.json` from an older version has no list and works without this check. `rowpull init orders:48213` adds the name.

## The policy

`rowpull.json` gives every column a decision:

```json
{
  "version": 1,
  "columns": { "created_at": "keep", "updated_at": "keep" },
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

- `review` means undecided, and it blocks the export.
- `columns` holds one decision for a name in all listed tables. An entry of a table always wins.
- A `keep` in `columns` skips columns that look sensitive or have another type. They need their own entry.
- A new table is not covered. rowpull asks about it, or refuses to export when there is no terminal.

Run `rowpull policy check` in CI. It fails when the schema has a column without a decision.

Before it writes anything, rowpull searches the output for values that the policy masks somewhere else, for example a customer's email inside a kept JSON column. If it finds one, it names the column, exports nothing, and asks what to do. Mask that column too, or accept a harmless match for that column only:

```json
"slug": { "action": "keep", "allow_leftovers": true }
```

The check finds exact copies only. A name that is partial or spelled differently is missed, and single names, short values and dates are not searched. It does not replace your review.

`rowpull help policy` lists all masks. `--policy FILE` uses a separate policy file instead.

## Relations without a foreign key

Laravel polymorphic relations and plain id columns are invisible to MySQL. Without them a slice can be incomplete. rowpull warns when it sees such columns, but it never follows a guess without your answer. The first export lists links that the data confirms (press `d`), and follows them after you continue. They are stored in `rowpull.json`:

```json
"relations": {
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

`ignore` marks columns that you checked and that are no relations. Use `--strict-relations` to turn the warning into an error. A separate file still works with `--relations FILE`.

Some tables know a person only by a phone number, an email or a username. rowpull does not follow those, but it says that they exist. `--verbose` prints a `foreign_keys` entry that you can add to `rowpull.json` to copy them too. The value is masked the same way on both sides. If two people share the number, you get the rows of both.

## Limits

- **Masked is not anonymous.** Kept columns, ids and links between rows can still identify people.
- **`keep` means copied as it is.** An email typed inside a kept text column is exported, unless the same email is masked in another column of the slice.
- **Suggestions are only a start.** They come from English column names. Review every line.
- **Deleted records are copied too.** If `deleted_at` is set, rowpull warns you, because an app with soft deletes does not show the record.
- **Relation warnings are guesses.** They come from column names, so some relations are missed. No warning does not prove that a slice is complete.
- **MySQL 8 only.** MySQL 5.7 and MariaDB are untested and probably fail.
- **Memory.** The whole slice is held in memory.
- **Decimals inside JSON** can change form, for example `1.10` to `1.1`.
- **The source server's query log** can contain the seed you type, key values used to find related rows, and a few kept values used in load checks. Other masked originals are not sent back. See "What the source server sees" in `rowpull help safety`.
- **Stable masks can change after a MySQL upgrade.** This matters only if you set `ROWPULL_MASK_KEY` to get the same masks in every run.

## Other tools

- [Jailer](https://github.com/Wisser/Jailer) is mature, supports many databases and has a desktop app. Choose it if you need more control than rowpull gives.
- [Greenmask](https://github.com/GreenmaskIO/greenmask) is a strong choice for PostgreSQL.

rowpull aims to be the small one: one command, MySQL first, and no export until every column has a decision.

## Develop

Needs Go and Docker. All test data is fake.

```bash
make up      # MySQL on 127.0.0.1:33306
make test
make demo    # the whole story, with fake data
make down
```

## License

[Apache-2.0](LICENSE)
