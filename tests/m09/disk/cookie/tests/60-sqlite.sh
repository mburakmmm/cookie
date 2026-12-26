# SQLite: transactions, WAL with writers in several processes, recovery.
sqlite3 --version | cut -d' ' -f1
sqlite3 a.db 'create table t(id integer primary key, v text); with recursive c(x) as (select 1 union all select x+1 from c where x<50000) insert into t select x, hex(x*x) from c; create index i on t(v); select count(*), max(v) from t; pragma integrity_check;'
sqlite3 a.db 'pragma journal_mode=wal'
for p in 1 2 3 4; do ( for i in $(seq 25); do sqlite3 -cmd '.timeout 20000' a.db "insert into t(v) values('p$p-$i')"; done ) & done; wait
sqlite3 a.db "select count(*) from t where v like 'p%-%'; pragma wal_checkpoint(truncate); pragma integrity_check;"
{ (sqlite3 a.db 'begin immediate; delete from t;' '.shell kill -9 $PPID'); } 2>/dev/null; sqlite3 a.db 'select count(*) from t'
sqlite3 b.db "attach 'a.db' as a; create table u as select * from a.t where id<10; select group_concat(v) from u;" '.dump u' | sha256sum
python3 -c 'import sqlite3; d=sqlite3.connect("a.db"); print(d.execute("select sum(length(v)) from t").fetchone())'
