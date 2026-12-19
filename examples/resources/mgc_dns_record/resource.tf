resource "mgc_dns_record" "www" {
  domain_id  = mgc_dns_domain.backend.id
  name       = "www"
  type       = "A"
  ttl        = 600
  dns_target = ["10.0.0.10", "10.0.0.11"]
}

resource "mgc_dns_record" "api" {
  domain_id  = mgc_dns_domain.backend.id
  name       = "api"
  type       = "CNAME"
  dns_target = [mgc_dns_record.www.fqdn]
}
