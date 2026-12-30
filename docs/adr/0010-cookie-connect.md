# ADR-0010: Cookie Connect'in yolu: wireguard-go ve kendi küçük yol katmanımız (M17.1)

- Durum: Kabul edildi (M17.1, 2026-12-30)
- İlgili: proje sahibinin 2026-12-30 kararı (önce yalnız doğrudan bağlantı, relay yok, ücretli hizmet yok), ROADMAP M17.1 ve M17.2. Kod cookie-os deposundadır (`internal/connect`, `internal/site`).

## Soru

`wireguard-go` şifreler ama NAT arkasındaki iki cihazı buluşturmaz. Bunu Tailscale istemcisi ile Headscale mi yapsın, yoksa kendimiz mi yazalım?

## Bakılanlar

| Seçenek | Artısı | Eksisi |
|---|---|---|
| Tailscale istemcisi + Headscale | Yıllardır sınanmış | İki cihaz birbirini bulurken ilk iletileri Tailscale'in relay'i (DERP) taşır; Headscale de kendi içinde bir DERP çalıştırır. Relay'siz kullanım desteklenen bir yol değildir. İkinci bir hesap ve onay sistemi getirir |
| `wireguard-go` + kendi yol katmanımız | Relay gerekmez; hesap, onay ve iptal Cookie ID'dedir; küçüktür (yaklaşık 700 satır) | Kendimiz bakarız; her yönlendiriciyi geçemez |
| Yalnız `wireguard-go`, elle port yönlendirme | En basiti | Kullanıcıdan yönlendirici ayarı ister |

## Karar

1. Şifreleme, anahtar değişimi ve oturumlar değiştirilmemiş `wireguard-go`'nundur (MIT). Yeni bir şifreleme protokolü yazılmaz.
2. Yol bulma kendi `conn.Bind` uygulamamızdır (`internal/connect/path.go`). Cihaz kendi adreslerini ve STUN'dan öğrendiği dış adresini siteye bildirir; site bunu yalnız aynı hesabın onaylı cihazlarına verir. İki taraf aynı anda birbirine kısa yoklama iletileri gönderir; bu, iki yönlendiricide de kapıyı açar. Yanıt gelen en hızlı adres kullanılır.
3. Yoklamalar WireGuard anahtarından ayrı bir anahtar çiftiyle kapatılır (NaCl box). Yanıt, sorulan adresten ve sorulan numarayla gelmedikçe yol sayılmaz.
4. STUN sunucuları `stun.cloudflare.com:3478` ve `turn.cloudflare.com:3478`'dir. Cloudflare belgesi STUN'u ücretsiz ve sınırsız olarak anlatır. İki ayrı sunucu, yönlendiricinin her karşı taraf için başka port verip vermediğini anlamak içindir. Adres ayarlanabilir. Sunucu yalnız cihazın dış adresini görür.
5. Adres aralığı 198.19.0.0/16'dır (RFC 2544). Tailscale'in kullandığı 100.64.0.0/10 ile çakışmaz.
6. İçeri gelen her şey kapalıdır: yalnız yanıtlar, ping ve açıkça açılmış portlar geçer (`filter.go`). Aynı ağda olmak, bilgisayarın servislerini açmaz.
7. Site erişilemezken kurulmuş bağlantılar sürer ve cihazlar son bilinen adreslerden yeniden bağlanmayı dener.
8. Cookie OS dışında (macOS, Linux, Windows) aynı program yetkisiz çalışır: TUN yerine süreç içindeki bir ağ yığınını (gVisor netstack, Apache-2.0) kullanır ve yalnız istenen porta bağlantı verir.

## Sonuçlar

- İki taraf da "sıkı" bir yönlendiricinin arkasındaysa (her karşı tarafa ayrı port) ya da UDP kapalıysa bağlantı kurulmaz. Cookie bunu nedeniyle söyler. Yalnız biri sıkıysa ve öteki port ayırt ediyorsa sonuç yine aynıdır.
- Relay eklenirse yeri bellidir: `Paths` içinde bir yol türü daha olur; şifreleme değişmez.
- Site hangi hesabın cihazlarının nerede olduğunu bellekte tutar, diske yazmaz. Trafiği görmez.
- Site kötü niyetli olsaydı ağa sahte bir cihaz ekleyebilirdi. Buna karşı yeni cihaz bütün cihazlarda bildirilir ve anahtarlar iki yerde karşılaştırılabilir. Anahtarların sahibin cihazlarınca imzalanması (Tailscale'deki "tailnet lock" gibi) yapılmadı.
- IPv6 yoktur (M19).
