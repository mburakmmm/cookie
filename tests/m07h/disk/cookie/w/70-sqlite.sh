#!/bin/sh
# sqlite: rollback journal, WAL (MAP_SHARED of the -shm file), POSIX locks.
db=/root/m07h.db; rm -f $db $db-wal $db-shm
sqlite3 $db 'create table t(a integer primary key, b text);'
sqlite3 $db "with recursive c(x) as (select 1 union all select x+1 from c where x<10000) insert into t(b) select 'row'||x from c; select count(*), sum(length(b)) from t;"
sqlite3 $db 'pragma journal_mode=wal;'
sqlite3 $db "insert into t(b) values('wal'); select count(*) from t;"
for i in 1 2 3 4; do sqlite3 $db "pragma busy_timeout=5000; insert into t(b) values('w$i');" & done; wait
sqlite3 $db 'select count(*) from t; pragma integrity_check;'
