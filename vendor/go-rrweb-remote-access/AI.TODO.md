Write a demo for the follwoing
- go server

/test-page (some stupid js interactive somewhat complex page for testing)

/remote-control
-> shows connected clients
-> allows to click on
-> then watches the client

/script.js?who= -> to be embedded in a foreign website

So a website including script.js turns controllable and observable
https://github.com/rrweb-io/rrweb

complete user story:

config.yaml (password=... control=no/invite/yes) password to protect remote-control
server starts

user loads website wihch includes link to script.js

support staff opens /remote-control and sees the active pages
with who hints.

clicks on it.
THen the go server sends message through socket to webpage and starts
duplicating the page on the page of the support person.

If the support person interacts with the HTML clone events get send to the
website and get simulated. enabling remote control. Yes there might be race
conditiotns that's ok.

Thus the flow is click -> send over socket -> empluate -> html will change
-> changed html diff will be sent back and update the display

The JS must be lazy eg rrweb etc only be loaded when requested. 
Thus use proper code splitting for script.js and bundling (eg esbuild or similar)
