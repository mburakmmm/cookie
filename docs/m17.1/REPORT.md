# M17.1 ve M17.2 — Cookie Connect

Tarih: 2026-12-30. Kod: cookie-os deposu (`internal/connect`, `internal/develop`, `internal/site/connect.go`, `cmd/cookie-connect`, `cmd/cookie`). Karar: [ADR-0010](../adr/0010-cookie-connect.md). Yalnız yerelde denendi; site Mac mini'ye kurulmadı.

## Ne var

- Bir Cookie ID'nin bilgisayarları tek ağda, doğrudan ve WireGuard ile şifreli konuşur. Relay yoktur.
- Yeni cihaz, ekrandaki kodun sitede geçiş anahtarıyla onaylanmasıyla girer. Anahtarlar cihazdan çıkmaz. Siteden çıkarmak cihazı iptal eder.
- Ayarlar'da "Cookie Connect" sayfası (iki stil, iki dil): katılma, aygıtlar, yolun gecikmesi ya da neden olmadığı, geliştirici erişimi, yapılanların listesi. Yeni aygıt ve erişim isteği masaüstünde bildirilir.
- İçeri gelen her şey kapalıdır; kullanıcı açarsa servisler, ayrıca açarsa geliştirici erişimi çalışır.
- `cookie deploy`, `run`, `debug`, `logs`, `apps`, `remove`, `shell` başka bir bilgisayardan cihaza çalışır. Cihazda her bilgisayara parolayla ayrıca izin verilir; istekler kullanıcı olarak koşar, root olarak değil.
- Aynı program macOS, Linux ve Windows'ta yetkisiz çalışır (`sdk/connect.sh` kaynak paketini yapar).

## Kanıt

| Test | arm64 | x86-64 |
|---|---|---|
| Yönlendirici benzetimi: aynı ev, iki ev, bir sıkı + bir açık, bir sıkı, iki sıkı, UDP yok; site yokken sürme, yönlendiricinin ve cihazın yeniden başlaması, iptal; yarış denetimiyle (`go test -race ./internal/connect`) | geçti (ana makinede) | — |
| Yabancının, sahte ve kaydedilmiş yoklamaların etkisizliği; bozuk girdi (368 bin deneme) | geçti (ana makinede) | — |
| Site: onaysız ve iptal edilmiş cihaz, başka hesap, sınırlar (`go test ./internal/site`, gerçek PostgreSQL) | geçti (ana makinede) | — |
| İki Cookie, iki ayrı yönlendirici arkasında, 14 denetim (`tests/kernel/homes.sh`) | 14/14 | 14/14 |
| Masaüstü ve Mac'teki geliştirici araçları: katılma, kapalı ve açık servis, izin, kurma, günlük, yığın dökümü, kabuk, kapatma, iptal (`desktop.sh … connect`) | 46/46 | 46/46 |

Ölçülen: iki ev arasında yol 0,4 s'de kuruldu; tünelden yaklaşık 10 MB/s geçti (HVF, 20 MB'lık dosya).

![Kodla katılma](evidence/01-code.png)
![İzin isteği](evidence/02-knocks.png)

## Bulunan ve düzeltilenler

- İki taraf aynı anda el sıkışınca ilk bağlantı 5 s gecikebiliyordu: artık biri başlar, öteki 0,7 s sonra gerekirse yardım eder.
- Cihazda servis yeniden başlayınca karşı taraf 8 s boyunca eski yolu deniyordu: port korunur ve susan yol hemen değiştirilir (1 s).
- STUN sonradan susarsa eski dış adres geçerli sayılıyor, neden yanlış söyleniyordu.
- İzni olmayan bilgisayara verilen yanıt, bağlantı erken kapandığı için yolda kaybolabiliyordu.

## İndirilenler

proxy.golang.org'dan, `vendor/` içinde (15 MB): `golang.zx2c4.com/wireguard` v0.0.0-20261024220952-b3bc704ef0ee (MIT, `h1:hByBPN/P/BVzJ591rJfvNhdoL94vmBtRbnVw77QJL20=`), `golang.zx2c4.com/wintun` (MIT, yalnız Windows), `golang.org/x/crypto` v0.62.0, `x/net` v0.65.0, `x/sys` v0.51.0, `x/time` v0.7.0 (BSD-3), `gvisor.dev/gvisor` v0.0.0-20250503011706-39ed1f5ac29c (Apache-2.0), `github.com/google/btree` v1.1.2 (Apache-2.0). Özetleri `go.sum`'dadır; lisans metinleri pakete girer. Çekirdeğe hiçbiri girmez.

## Yapılmayan ve denenmeyen

- 2026-12-30'da gerçek Cookie dizüstü (0.1.12) ile bir Mac, herkese açık site ve gerçek STUN ile aynı ev ağında denendi: katılma, izin ve kabuk çalıştı, yol doğrudandı, gecikme 5,3 ms. İki ayrı ev ağı hâlâ denenmedi.
- Windows ve Linux'ta `cookie-connect` yalnız derlendi; macOS'ta denendi.
- Relay yok: iki taraf da sıkı bir yönlendiricinin arkasındaysa (bazı mobil ağlar) bağlantı kurulmaz.
- IPv6 yok. Yeni cihazı eski cihazların imzalaması yok (ADR'de anlatıldı).
- Hata ayıklama, çıktıyı izlemek ve bütün goroutine yığınlarını almaktı. Adım adım hata ayıklama 0.1.15 ile geldi (`cookie debug -step`, [M20.1](../m20.1/REPORT.md)).
- Çekirdek tek ağ kartı kullanır; denemeler buna göre kuruldu.

## Ek: uzaktan deneme çekirdeği (2026-12-31)

`cookie kernel [-restart] CİHAZ IMAGE` bir çekirdeği cihazda yalnız bir kez açtırır; sonraki açılış şimdiki çekirdektir ve iki sürüm yuvası değişmez. Açılmayan ya da donan çekirdekten watchdog ile dönülür. `cookie crashes CİHAZ` duran çekirdeklerin son sözlerini okur. İkisi de cihazda ayrıca, parolayla verilen bir izin ister; bu izin bilgisayarın tamamını vermek demektir ve pencerede öyle yazar. UEFI değişkeni olmayan makinede yoktur.
