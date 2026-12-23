import{A as e,At as t,Dt as n,Mt as r,Ot as i,Ut as a,Vt as o,jt as s,xn as c}from"./index-nBAs0mqa.js";import{t as l}from"./ModuleConfigEditor-Bjge4mqO.js";import{t as u}from"./Module-MLGJcJqy.js";var d=o(),f=`https://janus.sw-servers.net/docs/bgp.md`,p=`# bird.conf - see docs/bgp.md.
# Protocols named haproxy_* are kept down while this node's HAProxy
# doesn't answer: put the routes HAProxy serves (an anycast address) there.

router id 192.0.2.1;            # this node's own address

protocol device {}

# The anycast address HAProxy serves - also an address of this node
# (network configuration) - withdrawn while HAProxy doesn't answer.
protocol static haproxy_anycast {
    ipv4;
    route 192.0.2.100/32 blackhole;
}

protocol bgp upstream {
    local 192.0.2.1 as 65001;
    neighbor 192.0.2.254 as 65000;
    # password "secret";        # TCP MD5, if the peer asks for one
    ipv4 {
        import none;
        export where proto = "haproxy_anycast";
    };
}
`,m={up:`ok`,start:`warn`,down:``,stop:`warn`};function h(){let o=e(`/api/network/bgp`,{every:3e3}),h=o.data;if(h?.state===`not_enabled`)return d.jsx(u,{module:`bgp`});let g=h?.protocols.filter(e=>e.held_down)||[];return d.jsxs(d.Fragment,{children:[d.jsx(r,{title:`BGP · bird`,subtitle:`Announce this node's addresses to your routers - an anycast address withdrawn while HAProxy doesn't answer`,actions:d.jsxs(`a`,{className:`button small`,href:f,target:`_blank`,rel:`noreferrer`,children:[`BGP guide `,d.jsx(c,{size:12})]})}),o.error&&d.jsx(t,{error:o.error}),d.jsxs(i,{title:`Protocols`,icon:a,actions:h&&d.jsxs(`div`,{className:`row`,children:[h.version&&d.jsxs(`span`,{className:`small muted`,children:[`BIRD `,h.version,` · router ID `,d.jsx(`span`,{className:`mono`,children:h.router_id})]}),d.jsxs(n,{tone:h.haproxy_healthy?`ok`:`danger`,dot:!0,children:[`HAProxy `,h.haproxy_healthy?`answers`:`not answering`]})]}),children:[h?h.configured?h.error?d.jsx(`div`,{className:`error-box`,children:h.error}):h.protocols.length?d.jsx(`div`,{className:`table-wrap`,children:d.jsxs(`table`,{children:[d.jsx(`thead`,{children:d.jsxs(`tr`,{children:[d.jsx(`th`,{children:`Protocol`}),d.jsx(`th`,{children:`Type`}),d.jsx(`th`,{children:`State`}),d.jsx(`th`,{children:`Info`}),d.jsx(`th`,{children:`Neighbor`}),d.jsx(`th`,{children:`Routes`}),d.jsx(`th`,{children:`Since`})]})}),d.jsx(`tbody`,{children:h.protocols.map(e=>d.jsxs(`tr`,{children:[d.jsx(`td`,{className:`mono`,children:e.name}),d.jsx(`td`,{children:e.protocol}),d.jsx(`td`,{children:d.jsx(n,{tone:m[e.state],dot:!0,children:e.state})}),d.jsx(`td`,{className:`small`,children:e.held_down?d.jsx(n,{tone:`danger`,children:`held down: HAProxy doesn't answer`}):d.jsxs(d.Fragment,{children:[e.info,e.last_error&&!e.info.includes(e.last_error)&&d.jsx(`div`,{className:`muted`,children:e.last_error})]})}),d.jsx(`td`,{className:`mono small`,children:e.neighbor_address?`${e.neighbor_address} AS${e.neighbor_as}`:`–`}),d.jsx(`td`,{className:`small`,children:e.channels.length?e.channels.map(e=>`${e.name} ${e.imported} in / ${e.exported} out`).join(`, `):`–`}),d.jsx(`td`,{className:`small mono`,children:e.since})]},e.name))})]})}):d.jsx(`span`,{className:`muted small`,children:`BIRD is starting…`}):d.jsx(`span`,{className:`muted small`,children:`No bird.conf is saved: BIRD doesn't run. Write one below.`}):d.jsx(s,{}),h&&d.jsxs(`p`,{className:`small muted`,style:{marginBottom:0},children:[g.length>0?`${g.map(e=>e.name).join(`, `)} held down until HAProxy answers again. `:``,`Protocols named `,d.jsx(`span`,{className:`mono`,children:`haproxy_*`}),` are kept down while this node's HAProxy doesn't answer. With the firewall extension, accept BGP:`,` `,d.jsx(`span`,{className:`mono`,children:`tcp dport 179 accept`}),`.`]})]}),d.jsx(`div`,{style:{marginTop:`1rem`},children:d.jsx(l,{base:`/api/network/bgp`,applyMethod:`NetworkService/BGPApplyConfig`,readMethod:`NetworkService/BGPGetConfig`,file:`bird.conf`,daemon:`BIRD`,starter:p,applyNote:`BIRD checks it, then reconfigures: sessions whose configuration doesn't change stay up.`,onApplied:o.reload})})]})}export{h as default};