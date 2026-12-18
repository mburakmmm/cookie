# Cookie — Agent çalışma sözleşmesi (v0.2)

Bu belge Cookie Kernel ve ileride Cookie OS geliştiren coding agent'lar için bağlayıcı çalışma talimatıdır. Kod yazmadan önce ilgili tasarım belgesini ve aktif milestone'u oku. Proje sahibi onaylamadan temel mimari kararları değiştirme.

## 1. Misyon

Cookie, Go ve gerektiğinde Assembly ile yazılmış, Linux uygulama ABI'sini hedefleyen bağımsız bir işletim sistemi çekirdeğidir. Cookie OS bunun resmi dağıtımıdır; kernel tek başına kullanılabilir, Cookie OS'ye bağımlı değildir. Önceki Cookie OS'nin kendine özgü syscall ve sınırlı yazılım ekosistemi sorunu tekrarlanmayacaktır.

## 2. Değişmez kurallar

- **Upstream Go:** Resmi, sabitlenmiş Go toolchain kullanılacak; GOROOT, compiler, linker veya runtime kaynakları fork/patch edilmeyecek. Özel GOOS tanımlanmayacak. Kernel Go ELF'i başlangıçta `GOOS=linux GOARCH=arm64 CGO_ENABLED=0` ile üretilecektir. Boot image oluşturmak, ELF yüklemek ve belgelenmiş stock linker seçenekleri kullanmak serbesttir; runtime makine koduna gizli patch yapmak yasaktır.
- **Shim first:** İlk tasarımın çalıştığını M00–M02 kapıları ile kanıtla. Cookie Shim runtime'ın ihtiyaçlarını sağlar; runtime'ın henüz başlatılmamış işlevlerine bağımlı bootstrap yasaktır. EL1 içinde stock runtime güvenilir değilse sessizce runtime değiştirme; fizibilite raporuyla dur ve alternatif korumalı Go domain tasarımını teklif et.
- **Linux ABI first:** Linux/arm64 kullanıcı ABI'si ve Linux 6.12 referans profili. ABI'deki gerçek davranışları uygula; syscall numarası sayısı tek başına başarı değildir. Kullanıcıya özel yeni syscall ekleme; Cookie servisleri standart IPC, device veya ioctl arayüzlerini tercih eder.
- **ARM64 first:** macOS Apple Silicon, QEMU `virt`, ilk emulator referansı TCG; mevcutsa HVF ek test platformudur. x86-64, q35 ve WSL2 ikinci hedeftir. ARMv7/AArch32 ve fiziksel Apple donanım desteği kapsam dışıdır.
- **Modüler monolitik:** İlk tasarım EL1 kernel + shim, EL0 uygulama. Kesinleştirme M00–M02 sonuçlarına bağlı. Mimariye özgü işlemler ortak kernel kodundan ayrılır.
- **Go-native:** G/M/P, GC, stack growth, preemption, channels, sync ve generics doğal biçimde kullanılmalı. CPU/context switch, MMU, vector table ve gerçek hard-IRQ gibi düşük seviyede Go kullanmak güvenli değilse Assembly kullan. Userspace thread'leri goroutine ile eşitleme.
- **Güvenlik:** Her syscall güven sınırıdır. User pointer doğrulama, copyin/copyout, credential, address-space ve kaynak kotası kontrollerini atlama. Kernel heap, fiziksel RAM, DMA ve MMIO aynı yönetim alanı değildir. Normal Go code hard-IRQ içine taşınmaz.
- **Dağıtım:** BSD-3-Clause, kernel ve dağıtım için bağımsız sürümleme; rolling release, nightly/testing/stable kanalları; imzalı artifact, doğrulama, rollback. Başka lisanslı kaynakları kopyalamadan lisans ve notice yükümlülüklerini kontrol et; Linux GPL kodunu doğrudan içeri alma.

## 3. Belge haritası

| Belge | Yetki alanı |
|---|---|
| VISION.md | Ürün hedefleri, kapsam, non-goals |
| ARCHITECTURE.md | Katmanlar, kernel mimarisi, güvenlik ve dağıtım sınırları |
| SHIM.md | Upstream runtime sözleşmesi, bootstrap, EL1/EL0, runtime yeterlilik testleri |
| LINUX_ABI.md | Linux uyumluluk profili, semantic testler, uygulama doğrulaması |
| ROADMAP.md | Faz sırası, bağımlılıklar, çıkış kapıları ve kanıtlar |

Bu dosyalar çelişirse en güncel proje sahibi kararı ve açıkça kaydedilmiş ADR geçerlidir. Çelişkiyi işin ortasında tahminle çözme. ROADMAP'te başarı sağlanmadan sonraki fazı başlatma; küçük, açıkça kapsam içi altyapı işleri hariç.

## 4. Uygulama disiplini

1. Başlangıçta `go version`, resmi dağıtım hash'i, target/toolchain, QEMU sürümü ve machine profile'ı kaydet. Go 1.27.x kararlı patch sürümünü resmi dağıtımdan doğrulayıp kilitle; tam patch numarası doğrulanmadan varsayım yapma.
2. Aktif milestone'un amaç, test ve risklerini yaz. Önce en küçük gerçek uçtan uca davranışı uygula; daha sonra genişlet.
3. Public API ve Linux ABI için davranış birim testleri, kernel için QEMU entegrasyon testleri yaz. Testin kendisi başarısızsa yeşil raporlama yapma.
4. Test edilemeyen, eksik, kısmi ya da yalnızca stub özellikleri net etiketle. Özellikle futex, mmap, clone, signals, preemption, OOM, file descriptors ve permissions için başarı dönen sahte implementasyon yasaktır.
5. Host testleri gerçek guest boot ve isolation testinin yerine geçmez. `-race` ancak desteklenen host-test alt bileşenleri için kullanılabilir; bare-metal'de çalıştığını iddia etme.
6. Sürücü, platform ve ABI kodunu common core'a sızdırma. Go'nun iç ABI'sine bağımlı her gerekli Assembly köprüsünü dar, açık sözleşmeli ve test edilebilir tut.
7. Panic/crash log, serial output, stack trace ve gerekirse GDB ile teşhis yapılabilmeli. Secret, signing key ve gerçek kullanıcı verisi depoya konulmaz.
8. Yeni bağımlılıkların lisansını, security etkisini, target derlenebilirliğini ve runtime çağrılarını incele. Kernel'de CGO veya gizli Linux host servisi kullanma.

## 5. Zorunlu token ekonomisi: Graphify + RTK

Graphify (https://github.com/Graphify-Labs/graphify) ve RTK / Rust Token Killer (https://github.com/rtk-ai/rtk) **geliştirme araçlarıdır**, Cookie'nin runtime veya dağıtım bağımlılığı değildir. Kullanımları agent için zorunludur; tasarruf adına doğruluk, güvenlik veya test kanıtından ödün verilmez.

### 5.1. Başlangıç kontrolü ve yapılandırma

- Her yeni agent oturumunda proje kökünde `graphify --help`, `rtk --version` ve `rtk gain` ile araçları doğrula. RTK'nin Rust Type Kit değil, Rust Token Killer olduğunu kontrol et. Araç yoksa resmi kaynaktan kurulum/izin durumunu çöz; erişim veya izin engelini raporla, sessizce kuralları atlama. İşletim sistemi genelindeki agent ayarlarını kullanıcı onayı olmadan değiştirme.
- Graphify grafiği yoksa ilk anlamlı kaynak dosyaları oluşur oluşmaz `GRAPHIFY_BACKEND=none graphify extract . --code-only` ile lokal kod grafiğini oluştur. Boş repo yalnızca ilk iskelet için istisnadır. Versions/config ve actual komutlar doğrulanır; gerekiyorsa installed sürümün `--help` ve resmi docs'u takip edilir.
- Repo kökünde `.graphifyrc` için `query_budget=1500`, `query_depth=2` başlangıç değerlerini kullan; `.graphifyignore` ile gerçekten mevcut build/cache, disk image, ELF artifact, vendored third-party source, raw log ve secret dizinlerini kapsam dışına al. Go ve Assembly kaynaklarını yanlışlıkla dışlama. Graphify default output (`graphify-out/`) generated artifact'tır. Tam graph/HTML export ve ücretli semantic labeling varsayılan olarak yapılmaz; hosted model/API'ye kod, doküman veya log göndermek için ayrı kullanıcı onayı gerekir.

### 5.2. Graphify-first (kod gezintisi)

1. Mimari, bağımlılık, call graph, package, syscall veya sembol hakkında araştırmadan önce küçük bir Graphify sorgusu yap. Örnekler: `graphify query "Linux syscall entry and shim dispatcher" --budget 1500 --depth 2`, `graphify path A B`, `graphify explain Symbol`. Kurulu sürüm destekliyorsa precise lookup (`def`, `callers`, `callees`, `outline`, `tests`) tercih et.
2. Sonuçtan ilgili dosya/sembolleri seç ve yalnızca gerekli gerçek source satırlarını oku. Değiştirilecek dosyayı, Assembly entry/ABI kontratını ve testleri **doğrudan source üzerinden** doğrula. Graphify'nin inferred edge'lerini gerçek davranış, test sonucu veya güvenlik kanıtı sayma.
3. `graph.json`, tam `GRAPH_REPORT.md`, tüm repository veya yüzlerce dosyayı context'e doldurma. İlk sorgu yetmezse kapsamı daralt/derinliği gerekçeli artır; graph eksik, stale, unsupported syntax veya yanlışysa scoped `rtk grep`/source inspection fallback kullan ve nedenini kaydet. Özellikle Assembly, build tags, runtime entry ve generated symbols için graph coverage'ı varsayma.
4. Anlamlı kod değişiklikleri batch'i, branch/pull veya milestone sonrası graph'ı incremental `GRAPHIFY_BACKEND=none graphify update .` ile güncelle. Her satır değişikliğinde full rebuild veya her soruda yeniden extraction yapma. Mevcut graph'ı sorgula ve tekrar kullan. Hook kurulumu ancak repo politikası/izin uygunsa.

### 5.3. RTK-first (terminal çıktısı)

Desteklenmiş komutlarda doğrudan `rtk` prefix kullanımı zorunludur (hook varsa double-wrap yapma). Örneğin:

```bash
rtk git status
rtk git diff --stat
rtk git diff -- path/to/file.go
rtk ls
rtk grep 'syscall' kernel/
rtk go test ./...
rtk go build ./...
rtk go vet ./...
rtk gain
rtk discover
```

- RTK sıkıştırması terminal/context içindir; testin kendisini, timeout'u veya exit code'u gizlemez. QEMU serial trace, panic, GDB, disassembly, syscall differential result ve provenance gibi kritik kanıtların **tam raw çıktısını** dosyaya kaydet; agent'a kısa özet ve ilgili aralıkları ver. Exact output gerekli olduğunda `rtk proxy <cmd>` (veya araç desteklemiyorsa raw command) kullan. RTK-filtered stdout'u binary/image, JSON, checksum, machine-readable fixture, raw artifact veya kaynak dosyaya redirect edip gerçek bytes diye kullanma.
- Desteklenmeyen komutları (örn. Graphify'nin kendi kısa query'leri, exact boot/assembly tools) doğrudan çalıştırabilirsin; dar çıktı al. Filtre bir hatayı belirsizleştiriyorsa ham çıktının ilgili bölümüne dön. Bu istisnalar test kanıtı için gereklidir, RTK'yi tamamen bypass gerekçesi değildir. `rtk gain` tahmini shell-output tasarrufudur, doğrudan API maliyet ölçümü değildir.

### 5.4. Genel context disiplini

- İlk oturumda AGENTS.md ve gerekli tasarım belgelerini oku; sonraki task'ta yalnızca aktif milestone, ilişkili belge bölümü ve değişen kararları yeniden yükle. Repo genelindeki dosyaları her tur baştan okutma.
- Dosya başına ihtiyacın olan sembol/aralık; küçük patch'ler; kısa, hedefli komut çıktıları; önce ilgili test, milestone sonunda gerekli full suite. Sırf token düşürmek için test suite atlama.
- Tek milestone üzerinde çalış; batch bağımsız araç işleri ölçülü gruplanır. Aynı komutu/dokümanı gereksiz tekrar etme, broad scan ve devasa log dump yapma. Yineleyen girişimler ilerleme sağlamıyorsa blocker ve minimum reproducer ile dur.
- Milestone handoff kısa ve kalıcı olsun: commit, gerçekleştirilen test, failed/skipped, raw evidence path, graph güncelliği, `rtk gain`/`discover` özeti, blocker ve sonraki yetkili iş. Önceki tüm konuşmayı tekrarlama. Agent'ın bu kuralları ihlal etmesi işin tamamlandığı anlamına gelmez; istisnalar gerekçeli kayda alınır.

## 6. Test ve teslimat

- Her değişiklik için çalıştırılabilir komutlar, test sonuçları ve beklenen/gerçek çıktı raporu.
- TCG serial boot, 1 ve çoklu CPU, MMU/user isolation, runtime stress ve Linux karşılaştırmaları için aşamaya uygun otomasyon.
- Milestone raporunda: uygulanan davranışlar, başarısız/atlanmış testler, kalan riskler, uyumluluk tablosu, bir sonraki adım. `PASS` ancak test gerçekten koştuysa.
- Her milestone'da bu belgelerin geçerli mimari kararlarla tutarlılığını koru. Gereksiz dosyalara bölme, yeni roadmap uydurma, kullanıcı onayı olmadan hedef kapsamını yükseltme.

## 7. İlk iş

Sadece M00: ELF bootstrap ve stok Go runtime fizibilitesi. Önce Graphify/RTK başlangıç kontrolü ve token ekonomisi kurallarını etkinleştir, ardından repo/CI iskeleti ve yeniden üretilebilir QEMU çalıştırma ile başla. Henüz desktop, copkg, geniş VFS, internet veya GUI işine girme. SHIM.md'deki A/B fizibilite yaklaşımına ve başarısızlık koşullarına uy.
