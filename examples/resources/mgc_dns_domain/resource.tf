resource "mgc_network_vpcs" "main" {
  name = "main"
}

resource "mgc_dns_domain" "backend" {
  domain_name = "backend.acme.corp"
  vpc_id      = mgc_network_vpcs.main.id
}
