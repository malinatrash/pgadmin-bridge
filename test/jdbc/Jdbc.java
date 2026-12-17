// Read-only check of the bridge with the real PostgreSQL JDBC driver; CONTRIBUTING.md says how to run it.
import java.math.BigDecimal;
import java.sql.*;
import java.util.*;

public class Jdbc {
  static int checks = 0, failed = 0;

  static void check(String what, Object got, Object want) {
    checks++;
    if (!String.valueOf(got).equals(String.valueOf(want))) { failed++; System.out.println("FAIL " + what + ": got " + got + ", want " + want); }
    else System.out.println("ok   " + what + " = " + got);
  }

  public static void main(String[] a) throws Exception {
    String url = "jdbc:postgresql://127.0.0.1:" + a[2] + "/" + a[1] + "?sslmode=disable&ApplicationName=jdbc-check";
    String schema = a.length > 3 ? a[3] : "public";
    Properties p = new Properties();
    p.setProperty("user", a[0]);
    p.setProperty("password", System.getenv("PGPASSWORD"));
    long t0 = System.currentTimeMillis();
    try (Connection c = DriverManager.getConnection(url, p)) {
      DatabaseMetaData md = c.getMetaData();
      System.out.println("connected in " + (System.currentTimeMillis() - t0) + " ms to " + md.getDatabaseProductVersion());
      check("isolation", c.getTransactionIsolation(), Connection.TRANSACTION_READ_COMMITTED);
      check("catalog", c.getCatalog(), a[1]);

      try (Statement s = c.createStatement();
           ResultSet r = s.executeQuery("select g, md5(g::text), g::numeric / 4, g % 2 = 0, array[g, g], null::text from generate_series(1, 5) g")) {
        int n = 0; BigDecimal last = null; boolean even = false; String arr = null; Object nul = "x";
        while (r.next()) { n++; last = r.getBigDecimal(3); even = r.getBoolean(4); arr = Arrays.toString((Integer[]) r.getArray(5).getArray()); nul = r.getObject(6); }
        check("plain statement rows", n, 5);
        check("numeric", last.stripTrailingZeros().toPlainString(), "1.25");
        check("bool", even, false);
        check("array", arr, "[5, 5]");
        check("null", nul, null);
        check("column type", r.getMetaData().getColumnTypeName(1), "int4");
      }

      try (Statement s = c.createStatement()) {
        s.setMaxRows(500);
        long t = System.currentTimeMillis(); int n = 0;
        try (ResultSet r = s.executeQuery("select g from generate_series(1, 300000) g")) { while (r.next()) n++; }
        check("setMaxRows(500) of 300000", n, 500);
        System.out.println("     took " + (System.currentTimeMillis() - t) + " ms");
      }

      c.setAutoCommit(false);
      try (Statement s = c.createStatement()) {
        s.setFetchSize(100);
        long sum = 0; int n = 0;
        try (ResultSet r = s.executeQuery("select g from generate_series(1, 1000) g")) { while (r.next()) { sum += r.getLong(1); n++; } }
        check("fetchSize(100) in a transaction, rows", n, 1000);
        check("fetchSize(100) in a transaction, sum", sum, 500500L);
      }
      c.commit();
      c.setAutoCommit(true);

      try (PreparedStatement ps = c.prepareStatement("select ?::int4 + 1, ?::text, ?::timestamptz, ?::uuid, ?::numeric, ?::bytea, ?::int4[], ?::text[]")) {
        UUID id = UUID.fromString("123e4567-e89b-12d3-a456-426614174000");
        Timestamp ts = Timestamp.valueOf("2026-10-21 12:00:00.5");
        for (int i = 0; i < 8; i++) {
          ps.setInt(1, i); ps.setString(2, "it's " + i); ps.setTimestamp(3, ts); ps.setObject(4, id);
          ps.setBigDecimal(5, new BigDecimal("-123.4500")); ps.setBytes(6, new byte[]{0, (byte) 0xff, 7});
          ps.setArray(7, c.createArrayOf("int4", new Integer[]{1, null, 3})); ps.setArray(8, c.createArrayOf("text", new String[]{"a, b", "q\"x"}));
          try (ResultSet r = ps.executeQuery()) {
            r.next();
            if (i == 0 || i == 7) {
              check("prepared #" + i + " int", r.getInt(1), i + 1);
              check("prepared #" + i + " text", r.getString(2), "it's " + i);
              check("prepared #" + i + " timestamptz", r.getTimestamp(3), ts);
              check("prepared #" + i + " uuid", r.getObject(4), id);
              check("prepared #" + i + " numeric", r.getBigDecimal(5), new BigDecimal("-123.4500"));
              System.out.println("     bytea through pgAdmin: " + new String(r.getBytes(6)));
              check("prepared #" + i + " int4[]", Arrays.toString((Integer[]) r.getArray(7).getArray()), "[1, null, 3]");
              check("prepared #" + i + " text[]", Arrays.toString((String[]) r.getArray(8).getArray()), "[a, b, q\"x]");
            }
          }
        }
      }

      int tables = 0; String first = null;
      try (ResultSet r = md.getTables(null, schema, "%", new String[]{"TABLE"})) { while (r.next()) { tables++; if (first == null) first = r.getString("TABLE_NAME"); } }
      System.out.println("ok   getTables(" + schema + ") = " + tables + " tables");
      if (first != null) {
        int cols = 0;
        try (ResultSet r = md.getColumns(null, schema, first, "%")) { while (r.next()) cols++; }
        System.out.println("ok   getColumns(" + schema + "." + first + ") = " + cols + " columns");
        try (Statement s = c.createStatement(); ResultSet r = s.executeQuery("select * from \"" + schema + "\".\"" + first + "\" limit 1")) {
          check("table of a result column", r.getMetaData().getTableName(1), first);
        }
      }

      try (Statement s = c.createStatement()) {
        s.executeQuery("select * from nope_table");
        check("an error", "none", "SQLException");
      } catch (SQLException e) {
        check("sqlstate of a missing table", e.getSQLState(), "42P01");
      }
      try (Statement s = c.createStatement(); ResultSet r = s.executeQuery("select 1")) { r.next(); check("statement after an error", r.getInt(1), 1); }
    }
    System.out.println((failed == 0 ? "ALL OK: " : "FAILED " + failed + " of ") + checks + " checks in " + (System.currentTimeMillis() - t0) + " ms");
    System.exit(failed == 0 ? 0 : 1);
  }
}
