import{A as e,At as t,Dt as n,Mt as r,On as i,Ot as a,Vt as o,jt as s,x as c,xn as l}from"./index-CO4m2HrQ.js";import{t as u}from"./ModuleConfigEditor-B9zGIYN6.js";import{t as d}from"./Module-s7QhMmaU.js";var f=o(),p=`https://janus.sw-servers.net/docs/vrrp.md`,m=`# keepalived.conf - see docs/vrrp.md.
# Every node of the group gets the same file, but for its priority.

track_file haproxy {
    # 0 while this node's HAProxy answers, 1 when it doesn't - kept by janusd.
    file /run/janus/keepalived/haproxy-health
}

vrrp_instance VI_1 {
    state BACKUP
    interface eth0
    virtual_router_id 51
    priority 100            # higher wins: give each node its own
    advert_int 1
    track_file {
        haproxy weight 0    # HAProxy not answering: give the virtual IPs up
    }
    virtual_ipaddress {
        192.0.2.100/24
    }
}
`,h={MASTER:`ok`,BACKUP:`info`,FAULT:`danger`,INIT:`warn`,STOP:``};function g(){let o=e(`/api/network/vrrp`,{every:3e3}),g=o.data;return g?.state===`not_enabled`?f.jsx(d,{module:`vrrp`}):f.jsxs(f.Fragment,{children:[f.jsx(r,{title:`VRRP · keepalived`,subtitle:`Virtual IPs shared by several nodes, moved to another one when this one fails - or when its HAProxy stops answering`,actions:f.jsxs(`a`,{className:`button small`,href:p,target:`_blank`,rel:`noreferrer`,children:[`VRRP guide `,f.jsx(l,{size:12})]})}),o.error&&f.jsx(t,{error:o.error}),f.jsxs(a,{title:`Instances`,icon:i,actions:g&&f.jsxs(n,{tone:g.haproxy_healthy?`ok`:`danger`,dot:!0,children:[`HAProxy `,g.haproxy_healthy?`answers`:`not answering`]}),children:[g?g.configured?g.error?f.jsx(`div`,{className:`error-box`,children:g.error}):g.instances.length?f.jsx(`div`,{className:`table-wrap`,children:f.jsxs(`table`,{children:[f.jsx(`thead`,{children:f.jsxs(`tr`,{children:[f.jsx(`th`,{children:`Instance`}),f.jsx(`th`,{children:`State`}),f.jsx(`th`,{children:`Interface`}),f.jsx(`th`,{children:`VRID`}),f.jsx(`th`,{children:`Priority`}),f.jsx(`th`,{children:`Virtual IPs`}),f.jsx(`th`,{children:`Since`})]})}),f.jsx(`tbody`,{children:g.instances.map(e=>f.jsxs(`tr`,{children:[f.jsx(`td`,{className:`mono`,children:e.name}),f.jsx(`td`,{children:f.jsx(n,{tone:h[e.state],dot:!0,children:e.state})}),f.jsx(`td`,{className:`mono`,children:e.interface}),f.jsx(`td`,{className:`mono`,children:e.vrid}),f.jsxs(`td`,{className:`mono`,title:`effective / configured`,children:[e.effective_priority,`/`,e.priority]}),f.jsx(`td`,{className:`mono`,children:(e.virtual_ips||[]).join(` `)}),f.jsx(`td`,{className:`small`,children:e.last_transition_unix?c(e.last_transition_unix*1e3):`–`})]},e.name))})]})}):f.jsx(`span`,{className:`muted small`,children:`keepalived is starting…`}):f.jsx(`span`,{className:`muted small`,children:`No keepalived.conf is saved: keepalived doesn't run. Write one below.`}):f.jsx(s,{}),g&&f.jsxs(`p`,{className:`small muted`,style:{marginBottom:0},children:[`Track `,f.jsx(`span`,{className:`mono`,children:g.haproxy_health_file}),` (track_file, weight 0) to give the virtual IPs up when this node's HAProxy stops answering. With the firewall extension, accept VRRP: `,f.jsx(`span`,{className:`mono`,children:`ip protocol 112 accept`}),`.`]})]}),f.jsx(`div`,{style:{marginTop:`1rem`},children:f.jsx(u,{base:`/api/network/vrrp`,applyMethod:`NetworkService/VRRPApplyConfig`,readMethod:`NetworkService/VRRPGetConfig`,file:`keepalived.conf`,daemon:`keepalived`,starter:m,applyNote:`keepalived checks it, then reloads it: instances whose state doesn't change keep their virtual IPs.`,onApplied:o.reload})})]})}export{g as default};