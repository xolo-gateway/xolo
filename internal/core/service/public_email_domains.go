package service

// publicEmailDomains are the domains of mailbox providers open to anyone: a
// rule on one of them would enroll people with nothing in common with the
// organization.
var publicEmailDomains = map[string]struct{}{
	"126.com": {}, "163.com": {}, "aim.com": {}, "aol.com": {}, "bbox.fr": {}, "bol.com.br": {},
	"fastmail.com": {}, "free.fr": {}, "gmail.com": {}, "gmx.com": {}, "gmx.de": {}, "gmx.fr": {},
	"gmx.net": {}, "googlemail.com": {}, "hey.com": {}, "hotmail.co.uk": {}, "hotmail.com": {},
	"hotmail.de": {}, "hotmail.es": {}, "hotmail.fr": {}, "hotmail.it": {}, "icloud.com": {},
	"laposte.net": {}, "libero.it": {}, "live.com": {}, "live.fr": {}, "mac.com": {}, "mail.com": {},
	"mail.ru": {}, "me.com": {}, "msn.com": {}, "naver.com": {}, "orange.fr": {}, "outlook.com": {},
	"outlook.es": {}, "outlook.fr": {}, "pm.me": {}, "proton.me": {}, "protonmail.com": {}, "qq.com": {},
	"rediffmail.com": {}, "sfr.fr": {}, "t-online.de": {}, "terra.com.br": {}, "tuta.io": {},
	"tutanota.com": {}, "uol.com.br": {}, "virgilio.it": {}, "wanadoo.fr": {}, "web.de": {},
	"yahoo.co.uk": {}, "yahoo.com": {}, "yahoo.de": {}, "yahoo.es": {}, "yahoo.fr": {}, "yahoo.it": {},
	"yandex.com": {}, "yandex.ru": {}, "ymail.com": {}, "zoho.com": {},
}

// IsPublicEmailDomain tells whether domain, normalized, belongs to a mailbox
// provider open to anyone.
func IsPublicEmailDomain(domain string) bool {
	_, public := publicEmailDomains[domain]
	return public
}
