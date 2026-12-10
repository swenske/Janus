# The lab router's BGP side, RouterOS 7: both nodes announce the anycast
# address (AS 65101) to the router (AS 65100) on the front network, with
# BFD at 200 ms x 3; multipath 2 keeps both routes (ECMP), spread by
# addresses and ports. The anycast address stays out of FastTrack:
# fast-tracked flows skip the multipath hash. VLAN interfaces, addresses,
# DHCP and the rest of the firewall are the lab's own.
/ip settings set ipv4-multipath-hash-policy=l4
/ip firewall filter add action=accept chain=input comment="lab: BGP from front" dst-port=179 in-interface=vlan20-front protocol=tcp
/ip firewall filter add action=accept chain=input comment="lab: BFD from front" dst-port=3784,3785 in-interface=vlan20-front protocol=udp
/ip firewall filter add action=accept chain=forward comment="lab: anycast out of FastTrack" dst-address=198.51.100.200 place-before=0
/ip firewall filter add action=accept chain=forward comment="lab: anycast out of FastTrack" src-address=198.51.100.200 place-before=0
/routing bfd configuration add comment="lab: BFD with the Janus nodes" interfaces=vlan20-front min-rx=200ms min-tx=200ms multiplier=3
/routing filter rule add chain=lab-janus-in comment="lab: only /32 routes of the anycast range" rule="if (dst in 198.51.100.192/26 && dst-len == 32) { accept } else { reject }"
/routing bgp instance add as=65100 multipath=2 name=lab router-id=203.0.113.1
/routing bgp connection add name=node-01 instance=lab local.address=203.0.113.1 .role=ebgp remote.address=203.0.113.21 .as=65101 hold-time=9s keepalive-time=3s input.filter=lab-janus-in use-bfd=yes
/routing bgp connection add name=node-02 instance=lab local.address=203.0.113.1 .role=ebgp remote.address=203.0.113.22 .as=65101 hold-time=9s keepalive-time=3s input.filter=lab-janus-in use-bfd=yes
