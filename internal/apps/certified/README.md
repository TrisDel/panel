Reports of `panelctl certify`, one per application and processor type:
`<app>-<arch>.json`. An application is offered on a machine only when a
passing report here is for the exact image its recipe names, on that
machine's processor type (design/appliances.md, decisions 70 and 73).

They come from the operator's machines -- the Pi (arm64) and the VM
(amd64) -- because images cannot be downloaded where the panel is built.
