<p align="center">
  <img src=".github/logo.svg" width="120" alt="rowpull logo: one row pulled out of a table, with its values hidden">
</p>

<h1 align="center">rowpull</h1>

<p align="center">
  <b>Copy one record from MySQL to your laptop, with everything it needs and with personal data hidden.</b>
</p>

<p align="center">
  <a href="https://github.com/itsumeshp/rowpull/actions/workflows/test.yml"><img src="https://github.com/itsumeshp/rowpull/actions/workflows/test.yml/badge.svg" alt="test"></a>
</p>

```bash
rowpull orders:48213
```

<p align="center">
  <img src=".github/demo.gif" width="800" alt="Demo in a terminal: rowpull finds 37 linked rows in 15 tables for one order, shows what it will hide, and writes orders-48213.sql">
</p>

## Why

A customer says the total of order 48213 is wrong. On your laptop everything works, because that order is not there.

You could:

- **Copy the whole production database.** It is slow, and now real customer data is on your laptop.
- **Copy the rows by hand.** The order, its items, the customer, the products, the payments. Miss one, and the page breaks.

rowpull copies that order and the rows it needs. Nothing personal has to come with it.

| | In production | In your copy |
|---|---|---|
| Order total | `120.43` | `120.43` |
| Customer name | `Asha Example` | `Kiroru Bopelele` |
| Email | `asha@example.test` | `upr3btmlqntx6c6bh@example.test` |
| Phone | `+1 555 0100 501` | `+9996892999677` |

The bug is still there. The customer is not. In this test shop with about 5,000 orders, the copy has 37 rows from 15 tables.

## Install

**Linux** (Intel or AMD):

```bash
curl -L https://github.com/itsumeshp/rowpull/releases/latest/download/rowpull_linux_amd64.tar.gz | tar -xz rowpull
mkdir -p ~/.local/bin && mv rowpull ~/.local/bin/
```

**macOS, Windows and Linux on ARM:** download the file from the [releases page](https://github.com/itsumeshp/rowpull/releases) and unpack it.

**With Go 1.23.4 or newer:**

```bash
go install github.com/itsumeshp/rowpull/cmd/rowpull@latest
```

**Updates:** rowpull tells you when a new version is out. To update, install it again the same way. Your `rowpull.json` files stay as they are.

## Quick start

**1. Say where the data is.** Use a database user that can only read.

```bash
export ROWPULL_DSN='reader:password@tcp(db.example.com:3306)/shop'
```

**2. Go to your project folder and copy a record.**

```bash
rowpull orders:48213     # table and id
rowpull orders           # or pick from the latest ids
```

rowpull asks if this is the right database, shows what it found, and asks what to hide:

```text
  ✓ Found 37 linked rows in 15 tables

    orders 1
    ├─ order_items 3
    │  ├─ products 3 ── categories 4
    │  └─ shipment_items 2, product_variants 2
    ├─ payments 2 ── refunds 1
    └─ order_events 4, comments 3, users 4, addresses 3, ...

  How do you want to continue?
  ❯ Hide everything unclear (safest)
    Hide personal data, keep 1 app setting
    Hide personal data, keep 1 app setting and real dates
    Choose columns myself
    Cancel
```

Press Enter for the safest choice. You get `orders-48213.sql`.

**3. Load it into your local database.** Run your migrations first, because the tables must exist.

```bash
export ROWPULL_LOCAL_DSN='root:password@tcp(127.0.0.1:3306)/shop_local'
rowpull orders:48213 --load
```

It shows where it will write and asks first. It never deletes a row.

**No database at hand?** With Go and Docker, clone this repository and run `make up` and `make demo`. It shows the whole story with a fake shop.

## Everyday commands

| Command | What it does |
|---|---|
| `rowpull orders:48213` | Writes `orders-48213.sql` |
| `rowpull orders` | Lists the latest ids, and you pick one |
| `rowpull orders:48213 --load` | Puts the record into your local database |
| `rowpull orders:48213 --dry-run` | Only shows what would be copied and hidden |
| `rowpull init orders:48213` | Changes what is hidden |
| `rowpull update --check` | Looks for a new version, installs nothing |
| `rowpull help` | Shows everything else |

Your answers are saved in `rowpull.json`, so the next run does not ask again. The file holds no data and no password. Commit it, and your team hides the same columns. Do not commit the `.sql` files.

## Before you use it on real data

> **This is an early version.** It is tested on MySQL 8.4 with a made-up shop, and with the schemas of two Laravel apps, Monica and BookStack.

- **Hidden is not anonymous.** Ids, visible columns and links between rows can still point to a person. Look at the file before you share it.
- **It judges columns by their English names.** A phone number inside a column called `info` can be missed if you make that column visible.
- **Hidden dates can be worked out.** They all move by the same number of days, and the time of day is real. Somebody who knows one real date of the record can calculate the others.
- **Some links are guesses.** MySQL does not know Laravel's `morphTo` relations or a plain `user_id` without a foreign key. rowpull looks for them, and warns if a column looks like a link but no table fits. It can still miss some.
- **It can bring other people's rows,** for example somebody who commented on the order. They are masked in the same way.
- **"Local" can be a tunnel.** `--load` writes only to a local address, but an SSH tunnel or a cloud proxy can lead from there to a real server. Read the server name before you say yes.
- **Only MySQL 8.** MySQL 5.7 and MariaDB are not tested. The interactive screens have only been used on Linux.

## Questions

<details>
<summary><b>Does it change my production database?</b></summary>

No. It only reads the source, in one read-only transaction. Your server's query log can contain the id you typed and the keys that were used to find related rows. `rowpull help safety` lists exactly what the server sees.
</details>

<details>
<summary><b>Does it connect to the internet?</b></summary>

Only to look for a new version. On a terminal it asks github.com at most once a day, and sends nothing about you or your database. GitHub sees your IP address, as for any visit. Scripts and CI do not ask. To switch it off, set `ROWPULL_NO_UPDATE_CHECK=1`.
</details>

<details>
<summary><b>What do the choices mean?</b></summary>

- **Hide everything unclear.** Ids, links, numbers, yes/no columns and fixed lists stay real, unless their name looks personal. Dates move by up to 180 days, all by the same distance, so their order stays right. Birth dates become empty or `2000-01-01`.
- **Hide personal data, keep app settings.** Also keeps short text such as `event_type` or `theme_color`, so the copy works better in your app. Press `d` to see the list first.
- **The same with real dates.** Birth dates stay hidden.
- **Choose columns myself.** A list with ticks. A tick means the real value is copied. Only app data, such as `theme_color`, starts ticked. A column that rowpull does not know starts hidden, because its name can be personal in any language. Space on a heading changes the whole group, Tab jumps to the next group, and typing searches by column or table. You see every real column before anything is saved.
</details>

<details>
<summary><b>I copied a record, but my app does not find it. Why?</b></summary>

It may be marked as deleted. Laravel hides records whose `deleted_at` is set. rowpull warns you when that is the case.
</details>

<details>
<summary><b>What happens if I load the same record again?</b></summary>

You choose: keep your local rows and add only what is missing, or overwrite them. A row that was deleted in production stays in your local database.
</details>

<details>
<summary><b>My source database is on my own machine. Why does --load refuse?</b></summary>

To protect the source, rowpull does not write to the server it reads from. If both databases are on your machine, add `--allow-same-server`. The source database itself is always refused.
</details>

<details>
<summary><b>How do I use it in several projects?</b></summary>

`ROWPULL_DSN` belongs to your terminal, not to the folder. So give each project its own variable names in its `rowpull.json`:

```json
"databases": ["shop", "shop_staging"],
"source_env": "SHOP_DSN",
"local_env": "SHOP_LOCAL_DSN"
```

rowpull fills in `databases` itself. If you are connected to a database that is not in the list, it stops before it reads a row. Only the name is compared, so two servers with a database `shop` look the same.
</details>

<details>
<summary><b>What does rowpull.json look like?</b></summary>

Every column has a decision, and an undecided one (`review`) blocks the export:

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

`columns` holds one decision for a name in all listed tables. The entry of a table wins. `rowpull help policy` lists all masks and rules.

Was the file made with version 0.2.1 or older? Then birth dates may still be only moved. rowpull warns about it, and `rowpull init orders:48213` offers to hide them.

Was it made with version 0.3.0 or older? Then columns such as `phone1` or `mobileno` may still be copied as they are. rowpull warns about these too, and `rowpull init orders:48213` offers to hide them. If you want the real values, your answer is saved as `{"action": "keep", "personal": true}`, and the warning stops. The same goes for `landline`, `mob`, `uan`, `upi_id`, `fname` and `lname` in files made with version 0.4.0 or older.
</details>

<details>
<summary><b>How do I add a link that rowpull missed?</b></summary>

Add it to `rowpull.json`. This one is a Laravel polymorphic relation:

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

`ignore` is for columns that only look like a link, and stops the warning about them. Tables that share just a phone number or an email are mentioned, but not followed. `rowpull help relations` explains how to add them.
</details>

<details>
<summary><b>It says a column shows a hidden value. What now?</b></summary>

Before it writes, rowpull searches the copy for values that it hid somewhere else, for example a customer's email inside a visible note. If it finds one, it exports nothing and asks. Hide that column too, or allow it if the match is harmless. The search finds exact copies only, so it does not replace your own look.
</details>

<details>
<summary><b>It says a visible column holds personal data. What now?</b></summary>

Names of columns can mislead, so rowpull also looks at the values that it is about to copy. An email address, card number, IBAN, Aadhaar number, PAN or UPI id in a visible column stops the export, also in scripts and CI. Hide the column, or choose to leave it readable. That is saved as `{"action": "keep", "personal": true}`, and nobody is asked again.

A number that is only as long as a phone number gives a warning, because an order number can look the same. So does a single Aadhaar number without spaces. Names of people and street addresses cannot be recognised this way, so still read the list of columns.
</details>

<details>
<summary><b>Can I use it in CI or in a script?</b></summary>

Yes. Without a terminal it never asks. It fails if a column is undecided or the database is not the expected one. `rowpull policy check` fails when your schema has a column without a decision.
</details>

<details>
<summary><b>Are there other limits?</b></summary>

- The whole copy is held in memory.
- Decimals inside JSON can change form, for example `1.10` to `1.1`.
- A date at the very end of what MySQL can store stops there when it moves, so two such dates can become equal.
- Fake values differ in each run, unless you set `ROWPULL_MASK_KEY`. With a key, they can still change after a MySQL upgrade.
</details>

## Other tools

- [Jailer](https://github.com/Wisser/Jailer) is mature, supports many databases and has a desktop app. Choose it if you need more control.
- [Greenmask](https://github.com/GreenmaskIO/greenmask) is a strong choice for PostgreSQL.

rowpull aims to be the small one: one command, for MySQL, and hidden by default.

## Help make it better

Did it miss a link, or show something personal? Please [open an issue](https://github.com/itsumeshp/rowpull/issues) with the column name and type. Never paste real data.

To work on the code you need Go and Docker. All test data is fake.

```bash
make up      # MySQL on 127.0.0.1:33306
make test
make down
```

## License

[Apache-2.0](LICENSE)
