# M13 — Performans (sürüyor)

Durum: ölçüm yapıldı, hedefler yazıldı, düzeltmeler sürüyor. Bu belgede yalnızca koşmuş ölçümler var.

## 1. Başlangıç ölçümü (düzeltmeden önce, çekirdek 0.1.7)

ARM64, HVF, 4 CPU, 2 GiB; aynı Debian 13 diski, önce Linux 6.12, sonra Cookie, ardışık, birer koşu. Saniye, konuğun `/proc/uptime` değerinden.

| Senaryo | Linux | Cookie | Oran |
|---|---|---|---|
| 10-debian | 0,28 | 0,72 | 2,6× |
| 15-dpkg | 0,19 | 0,98 | 5,2× |
| 20-bash | 0,57 | 0,74 | 1,3× |
| 25-tools | 1,79 | 4,16 | 2,3× |
| 30-python | 0,62 | 1,14 | 1,8× |
| 40-git | 0,34 | 4,02 | 11,8× |
| 50-curl | 1,28 | 2,37 | 1,9× |
| 60-sqlite | 0,19 | 1,89 | 9,9× |
| 70-gcc | 2,79 | 11,01 | 3,9× |
| 80-go | 3,80 | 26,94 | 7,1× |
| Toplam | 11,85 | 53,97 | 4,6× |

x86-64 (KVM), açılış, masaüstü gecikmesi, disk ve ağ: henüz ölçülmedi.

## 2. Hedefler

Aynı ölçümde toplam en fazla 2,5×, hiçbir senaryo 4×'ten fazla değil.

## 3. 80-go profili (düzeltmeden önce)

28 s; CPU zamanı: %61 boşta, %5 kullanıcı kodu, %34 çekirdek (yarısından çoğu `runtime.futex`). 719 bin sistem çağrısı, 1,41 milyon sayfa hatası (1,28 milyonu anonim bellek), 2,5 milyon goroutine el değiştirmesi, 1,13 milyon sayfa fault-around ile. Shim içindeki süre profilde görünmez (kesmeler kapalı).
