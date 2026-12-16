# Appendix A spike v2 (redacted)
EMAIL=REDACTED@REDACTED
PW_META pw_len=19 hyphens=3 internal_spaces=0 has_letter=True has_digit=False

## 1 unauth well-known
PROPFIND https://contacts.icloud.com/.well-known/carddav auth=no depth=0 ua=python-default
Status: 401 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:51 GMT; Content-Length=0; Connection=close; X-Responding-Instance=carddav:3:p62-carddav-675f77d845-rmkzq:8080:2646B1416:9b4030e8d2d2; WWW-Authenticate=X-MobileMe-AuthToken realm="Newcastle", Basic realm="Newcastle"; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=62; via=xrail:icloud-xrail-group180-ext-c9ff6b459-tqq8p:8301:26R423:grp180,631194250daa17e24277dea86cf30319:aec3dd52ba19acb6d1c79656999f523f:usrmr3; X-Apple-Request-UUID=e96c6a2b-0359-4b7e-bb6f-a77b62c1daa2; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=1
Body:


## 2 auth well-known default-UA
PROPFIND https://contacts.icloud.com/.well-known/carddav auth=yes depth=0 ua=python-default
Status: 207 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:51 GMT; Content-Type=application/xml; charset=UTF-8; Transfer-Encoding=chunked; Connection=close; X-Responding-Instance=carddav:3:p33-carddav-d756d7bbf-cncrs:8080:2646B1416:9b4030e8d2d2; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=33; via=xrail:icloud-xrail-group101-ext-50pct-7677454cc-n7pk8:8301:26R423:grp101,631194250daa17e24277dea86cf30319:ac73e0376c3853d7bfda124e1e7559bc:usrmr3; X-Apple-Request-UUID=a0091594-47f2-4776-a711-a7d2aa03e19a; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=139
Body:
<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">

	<response>
		<href>/.well-known/carddav/</href>
		
        
		
		<propstat>
			<prop>
				<current-user-principal/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

</multistatus>


## 3 auth well-known GET
GET https://contacts.icloud.com/.well-known/carddav auth=yes depth=None ua=python-default
Status: 400 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:52 GMT; Content-Type=text/plain; charset=UTF-8; Content-Length=20; Connection=close; X-Responding-Instance=carddav:3:p33-carddav-d756d7bbf-nbgx5:8080:2646B1416:9b4030e8d2d2; Vary=origin; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=33; via=xrail:icloud-xrail-group101-ext-50pct-7677454cc-n7pk8:8301:26R423:grp101,631194250daa17e24277dea86cf30319:ac73e0376c3853d7bfda124e1e7559bc:usrmr3; X-Apple-Request-UUID=856131a1-b5a7-4a84-8d6e-a66eb4812d22; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=77
Body:
Invalid resource URL

## 5 auth root principal
PROPFIND https://contacts.icloud.com/ auth=yes depth=0 ua=python-default
Status: 207 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:52 GMT; Content-Type=application/xml; charset=UTF-8; Transfer-Encoding=chunked; Connection=close; X-Responding-Instance=carddav:3:p33-carddav-d756d7bbf-zwdgr:8080:2646B1416:9b4030e8d2d2; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=33; via=xrail:icloud-xrail-group101-ext-50pct-7677454cc-n7pk8:8301:26R423:grp101,631194250daa17e24277dea86cf30319:c8fa528fe2274606a628bf53435b971c:usrmr3; X-Apple-Request-UUID=155c96a8-1ed0-49c8-99f4-847d1511ed01; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=82
Body:
<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">

	<response>
		<href>/</href>
		
		<propstat>
			<prop>
			
			
            
			<current-user-principal>
			    <href>/DSID-REDACTED/principal/</href>
			</current-user-principal>
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
            
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
        
	</response>

</multistatus>


START candidates: ['https://contacts.icloud.com/', 'https://contacts.icloud.com/DSID-REDACTED/principal/', 'https://contacts.icloud.com/.well-known/carddav/']

## 6 principal
PROPFIND https://contacts.icloud.com/ auth=yes depth=0 ua=python-default
Status: 207 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:52 GMT; Content-Type=application/xml; charset=UTF-8; Transfer-Encoding=chunked; Connection=close; X-Responding-Instance=carddav:3:p33-carddav-d756d7bbf-5wjhh:8080:2646B1416:9b4030e8d2d2; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=33; via=xrail:icloud-xrail-group101-ext-50pct-7677454cc-t86tk:8301:26R423:grp101,631194250daa17e24277dea86cf30319:8b56aa74d9167f3e003b10d1819c313a:usrmr3; X-Apple-Request-UUID=585a6bd9-f840-41b9-a4b7-310f2aec5a5c; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=83
Body:
<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">

	<response>
		<href>/</href>
		
		<propstat>
			<prop>
			
			
            
			<current-user-principal>
			    <href>/DSID-REDACTED/principal/</href>
			</current-user-principal>
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
            
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
        
	</response>

</multistatus>


## 7 home-set
PROPFIND https://contacts.icloud.com/ auth=yes depth=0 ua=python-default
Status: 207 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:53 GMT; Content-Type=application/xml; charset=UTF-8; Transfer-Encoding=chunked; Connection=close; X-Responding-Instance=carddav:3:p33-carddav-d756d7bbf-cz57q:8080:2646B1416:9b4030e8d2d2; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=33; via=xrail:icloud-xrail-group101-ext-canary-578b95c6c8-mz96x:8301:26R430:grp101,631194250daa17e24277dea86cf30319:5214d07ff35b6abba4888425f21c4df7:usrmr3; X-Apple-Request-UUID=f7dc635a-c5f6-476c-8eb1-4a39722ad8ae; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=71
Body:
<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">

	<response>
		<href>/</href>
		
        
		
		<propstat>
			<prop>
				<addressbook-home-set xmlns="urn:ietf:params:xml:ns:carddav"/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

</multistatus>


## 8 collections
PROPFIND https://contacts.icloud.com/ auth=yes depth=1 ua=python-default
Status: 207 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:53 GMT; Content-Type=application/xml; charset=UTF-8; Transfer-Encoding=chunked; Connection=close; X-Responding-Instance=carddav:3:p33-carddav-d756d7bbf-5wjhh:8080:2646B1416:9b4030e8d2d2; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=33; via=xrail:icloud-xrail-group101-ext-50pct-7677454cc-n7pk8:8301:26R423:grp101,631194250daa17e24277dea86cf30319:c8fa528fe2274606a628bf53435b971c:usrmr3; X-Apple-Request-UUID=ea89a858-b3d9-4eb3-8d4f-2fdd50d4d81e; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=74
Body:
<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">

	<response>
		<href>/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

</multistatus>

HREFS: ['/']
RESPONSE BLOCKS:
<response>
		<href>/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

## 7 home-set
PROPFIND https://contacts.icloud.com/DSID-REDACTED/principal/ auth=yes depth=0 ua=python-default
Status: 207 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:53 GMT; Content-Type=application/xml; charset=UTF-8; Transfer-Encoding=chunked; Connection=close; X-Responding-Instance=carddav:3:p51-carddav-7b95cd6675-6l2cv:8080:2646B1416:9b4030e8d2d2; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=51; via=xrail:icloud-xrail-group115-ext-6b6bcd79d6-xxmh4:8301:26R423:grp115,631194250daa17e24277dea86cf30319:5214d07ff35b6abba4888425f21c4df7:usrmr3; X-Apple-Request-UUID=89726c68-eab5-4865-9aef-5f03d10b4d89; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=73
Body:
<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">

	<response>
		<href>/DSID-REDACTED/principal/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
            
            
            
            
            
             
             
             
             
             
             
             
                <addressbook-home-set xmlns="urn:ietf:params:xml:ns:carddav">
                    <href xmlns="DAV:">https://p51-contacts.icloud.com:443/DSID-REDACTED/carddavhome/</href>
                </addressbook-home-set>
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
        
	</response>

</multistatus>


## 8 collections
PROPFIND https://contacts.icloud.com/DSID-REDACTED/principal/ auth=yes depth=1 ua=python-default
Status: 207 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:54 GMT; Content-Type=application/xml; charset=UTF-8; Transfer-Encoding=chunked; Connection=close; X-Responding-Instance=carddav:3:p52-carddav-6d784d57f6-ngd7s:8080:2646B1416:9b4030e8d2d2; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=52; via=xrail:icloud-xrail-group116-ext-97c6cc5c6-z8lbf:8301:26R423:grp116,631194250daa17e24277dea86cf30319:7d4ddbd4cf789fa316b3625c9ba386b1:usrmr3; X-Apple-Request-UUID=d948a8da-fdcf-40cf-99ff-e931d4ffb735; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=63
Body:
<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">

	<response>
		<href>/DSID-REDACTED/principal/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
            
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
                <displayname>Jason Quijano</displayname>
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<resourcetype/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

</multistatus>

HREFS: ['/DSID-REDACTED/principal/']
RESPONSE BLOCKS:
<response>
		<href>/DSID-REDACTED/principal/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
            
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
                <displayname>Jason Quijano</displayname>
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<resourcetype/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

## 8 collections
PROPFIND https://p51-contacts.icloud.com:443/DSID-REDACTED/carddavhome/ auth=yes depth=1 ua=python-default
Status: 207 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:54 GMT; Content-Type=application/xml; charset=UTF-8; Transfer-Encoding=chunked; Connection=close; X-Responding-Instance=carddav:3:p51-carddav-7b95cd6675-d85vw:8080:2646B1416:9b4030e8d2d2; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=51; via=xrail:icloud-xrail-group115-ext-6b6bcd79d6-5x6bq:8301:26R423:grp115,631194250daa17e24277dea86cf30319:6c237b4fff4bed3daf6036d7448ee835:usrmr3; X-Apple-Request-UUID=ea2ca419-d0f2-41fe-8924-6e2c9867c3ec; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=67
Body:
<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">

	<response>
		<href>/DSID-REDACTED/carddavhome/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

	<response>
		<href>/DSID-REDACTED/carddavhome/card/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>
<addressbook xmlns="urn:ietf:params:xml:ns:carddav"/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

</multistatus>

HREFS: ['/DSID-REDACTED/carddavhome/', '/DSID-REDACTED/carddavhome/card/']
RESPONSE BLOCKS:
<response>
		<href>/DSID-REDACTED/carddavhome/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>
---
<response>
		<href>/DSID-REDACTED/carddavhome/card/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>
<addressbook xmlns="urn:ietf:params:xml:ns:carddav"/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

## 6 principal
PROPFIND https://contacts.icloud.com/DSID-REDACTED/principal/ auth=yes depth=0 ua=python-default
Status: 207 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:54 GMT; Content-Type=application/xml; charset=UTF-8; Transfer-Encoding=chunked; Connection=close; X-Responding-Instance=carddav:3:p52-carddav-6d784d57f6-r6r89:8080:2646B1416:9b4030e8d2d2; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=52; via=xrail:icloud-xrail-group116-ext-97c6cc5c6-6l2fb:8301:26R423:grp116,631194250daa17e24277dea86cf30319:4525ec747bc65e5247d25e55d292a80d:usrmr3; X-Apple-Request-UUID=7a42bb66-1666-4737-8557-c1b878f3a73d; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=52
Body:
<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">

	<response>
		<href>/DSID-REDACTED/principal/</href>
		
		<propstat>
			<prop>
			
			
            
			<current-user-principal>
			    <href>/DSID-REDACTED/principal/</href>
			</current-user-principal>
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
            
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
        
	</response>

</multistatus>


## 7 home-set
PROPFIND https://contacts.icloud.com/DSID-REDACTED/principal/ auth=yes depth=0 ua=python-default
Status: 207 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:55 GMT; Content-Type=application/xml; charset=UTF-8; Transfer-Encoding=chunked; Connection=close; X-Responding-Instance=carddav:3:p51-carddav-7b95cd6675-kxlp2:8080:2646B1416:9b4030e8d2d2; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=51; via=xrail:icloud-xrail-group115-ext-6b6bcd79d6-xxmh4:8301:26R423:grp115,631194250daa17e24277dea86cf30319:5214d07ff35b6abba4888425f21c4df7:usrmr3; X-Apple-Request-UUID=10b1b067-a264-4a4a-b5c7-e2ae77a6df8c; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=64
Body:
<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">

	<response>
		<href>/DSID-REDACTED/principal/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
            
            
            
            
            
             
             
             
             
             
             
             
                <addressbook-home-set xmlns="urn:ietf:params:xml:ns:carddav">
                    <href xmlns="DAV:">https://p51-contacts.icloud.com:443/DSID-REDACTED/carddavhome/</href>
                </addressbook-home-set>
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
        
	</response>

</multistatus>


## 8 collections
PROPFIND https://contacts.icloud.com/DSID-REDACTED/principal/ auth=yes depth=1 ua=python-default
Status: 207 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:55 GMT; Content-Type=application/xml; charset=UTF-8; Transfer-Encoding=chunked; Connection=close; X-Responding-Instance=carddav:3:p52-carddav-6d784d57f6-psfd2:8080:2646B1416:9b4030e8d2d2; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=52; via=xrail:icloud-xrail-group116-ext-97c6cc5c6-mjvhp:8301:26R423:grp116,631194250daa17e24277dea86cf30319:30925e47498b8d9939fe7d05c5d866e7:usrmr3; X-Apple-Request-UUID=3a2a8d04-1e09-4e05-a6da-1f690fec9acb; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=52
Body:
<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">

	<response>
		<href>/DSID-REDACTED/principal/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
            
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
                <displayname>Jason Quijano</displayname>
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<resourcetype/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

</multistatus>

HREFS: ['/DSID-REDACTED/principal/']
RESPONSE BLOCKS:
<response>
		<href>/DSID-REDACTED/principal/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
            
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
                <displayname>Jason Quijano</displayname>
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<resourcetype/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

## 8 collections
PROPFIND https://p51-contacts.icloud.com:443/DSID-REDACTED/carddavhome/ auth=yes depth=1 ua=python-default
Status: 207 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:55 GMT; Content-Type=application/xml; charset=UTF-8; Transfer-Encoding=chunked; Connection=close; X-Responding-Instance=carddav:3:p52-carddav-6d784d57f6-wqll7:8080:2646B1416:9b4030e8d2d2; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=52; via=xrail:icloud-xrail-group116-ext-97c6cc5c6-m5jjg:8301:26R423:grp116,631194250daa17e24277dea86cf30319:0b08c1c8632c4010a9570539b9611b7b:usrmr3; X-Apple-Request-UUID=27d906bf-bf5d-490b-8c4b-c24b5fb98dbf; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=60
Body:
<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">

	<response>
		<href>/DSID-REDACTED/carddavhome/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

	<response>
		<href>/DSID-REDACTED/carddavhome/card/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>
<addressbook xmlns="urn:ietf:params:xml:ns:carddav"/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

</multistatus>

HREFS: ['/DSID-REDACTED/carddavhome/', '/DSID-REDACTED/carddavhome/card/']
RESPONSE BLOCKS:
<response>
		<href>/DSID-REDACTED/carddavhome/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>
---
<response>
		<href>/DSID-REDACTED/carddavhome/card/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>
<addressbook xmlns="urn:ietf:params:xml:ns:carddav"/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

## 7 home-set
PROPFIND https://contacts.icloud.com/DSID-REDACTED/principal/ auth=yes depth=0 ua=python-default
Status: 207 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:56 GMT; Content-Type=application/xml; charset=UTF-8; Transfer-Encoding=chunked; Connection=close; X-Responding-Instance=carddav:3:p51-carddav-7b95cd6675-vzmv9:8080:2646B1416:9b4030e8d2d2; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=51; via=xrail:icloud-xrail-group115-ext-6b6bcd79d6-h4hqx:8301:26R423:grp115,631194250daa17e24277dea86cf30319:3cb815a62f82c8b050e04984e061372a:usrmr3; X-Apple-Request-UUID=4d53df6f-4ba5-4606-83f4-c5416795419a; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=107
Body:
<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">

	<response>
		<href>/DSID-REDACTED/principal/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
            
            
            
            
            
             
             
             
             
             
             
             
                <addressbook-home-set xmlns="urn:ietf:params:xml:ns:carddav">
                    <href xmlns="DAV:">https://p51-contacts.icloud.com:443/DSID-REDACTED/carddavhome/</href>
                </addressbook-home-set>
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
        
	</response>

</multistatus>


## 8 collections
PROPFIND https://contacts.icloud.com/DSID-REDACTED/principal/ auth=yes depth=1 ua=python-default
Status: 207 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:56 GMT; Content-Type=application/xml; charset=UTF-8; Transfer-Encoding=chunked; Connection=close; X-Responding-Instance=carddav:3:p52-carddav-6d784d57f6-psfd2:8080:2646B1416:9b4030e8d2d2; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=52; via=xrail:icloud-xrail-group116-ext-97c6cc5c6-z8lbf:8301:26R423:grp116,631194250daa17e24277dea86cf30319:7d4ddbd4cf789fa316b3625c9ba386b1:usrmr3; X-Apple-Request-UUID=1a00ed80-2869-4b0a-b3de-2560dc10d38e; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=50
Body:
<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">

	<response>
		<href>/DSID-REDACTED/principal/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
            
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
                <displayname>Jason Quijano</displayname>
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<resourcetype/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

</multistatus>

HREFS: ['/DSID-REDACTED/principal/']
RESPONSE BLOCKS:
<response>
		<href>/DSID-REDACTED/principal/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
            
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
                <displayname>Jason Quijano</displayname>
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<resourcetype/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

## 8 collections
PROPFIND https://p51-contacts.icloud.com:443/DSID-REDACTED/carddavhome/ auth=yes depth=1 ua=python-default
Status: 207 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:56 GMT; Content-Type=application/xml; charset=UTF-8; Transfer-Encoding=chunked; Connection=close; X-Responding-Instance=carddav:3:p51-carddav-7b95cd6675-7n7xd:8080:2646B1416:9b4030e8d2d2; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=51; via=xrail:icloud-xrail-group115-ext-6b6bcd79d6-xxmh4:8301:26R423:grp115,631194250daa17e24277dea86cf30319:8b56aa74d9167f3e003b10d1819c313a:usrmr3; X-Apple-Request-UUID=ad35b681-f71b-46c9-afc9-794bdd127c6d; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=57
Body:
<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">

	<response>
		<href>/DSID-REDACTED/carddavhome/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

	<response>
		<href>/DSID-REDACTED/carddavhome/card/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>
<addressbook xmlns="urn:ietf:params:xml:ns:carddav"/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

</multistatus>

HREFS: ['/DSID-REDACTED/carddavhome/', '/DSID-REDACTED/carddavhome/card/']
RESPONSE BLOCKS:
<response>
		<href>/DSID-REDACTED/carddavhome/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>
---
<response>
		<href>/DSID-REDACTED/carddavhome/card/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>
<addressbook xmlns="urn:ietf:params:xml:ns:carddav"/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

## 6 principal
PROPFIND https://contacts.icloud.com/.well-known/carddav/ auth=yes depth=0 ua=python-default
Status: 207 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:56 GMT; Content-Type=application/xml; charset=UTF-8; Transfer-Encoding=chunked; Connection=close; X-Responding-Instance=carddav:3:p33-carddav-d756d7bbf-827qb:8080:2646B1416:9b4030e8d2d2; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=33; via=xrail:icloud-xrail-group101-ext-100pct-6d9f4cb6b5-pchvg:8301:26R423:grp101,631194250daa17e24277dea86cf30319:ed1e3022207b62f403dd24c050e18518:usrmr3; X-Apple-Request-UUID=f2b51c61-dc73-450a-9e50-58d7f45aa70b; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=76
Body:
<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">

	<response>
		<href>/.well-known/carddav/</href>
		
        
		
		<propstat>
			<prop>
				<current-user-principal/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

</multistatus>


## 7 home-set
PROPFIND https://contacts.icloud.com/.well-known/carddav/ auth=yes depth=0 ua=python-default
Status: 207 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:57 GMT; Content-Type=application/xml; charset=UTF-8; Transfer-Encoding=chunked; Connection=close; X-Responding-Instance=carddav:3:p33-carddav-d756d7bbf-bkggk:8080:2646B1416:9b4030e8d2d2; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=33; via=xrail:icloud-xrail-group101-ext-50pct-7677454cc-44478:8301:26R423:grp101,631194250daa17e24277dea86cf30319:5aecb4e28bd4f4ceb0870506245d94f7:usrmr3; X-Apple-Request-UUID=2daaf223-d8ac-4557-a87b-3994d480bc1e; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=87
Body:
<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">

	<response>
		<href>/.well-known/carddav/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
            
            
            
            
            
             
             
             
             
             
             
             
                <addressbook-home-set xmlns="urn:ietf:params:xml:ns:carddav">
                    <href xmlns="DAV:">https://p33-contacts.icloud.com:443/DSID-REDACTED/carddavhome/</href>
                </addressbook-home-set>
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
        
	</response>

</multistatus>


## 8 collections
PROPFIND https://contacts.icloud.com/.well-known/carddav/ auth=yes depth=1 ua=python-default
Status: 207 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:57 GMT; Content-Type=application/xml; charset=UTF-8; Transfer-Encoding=chunked; Connection=close; X-Responding-Instance=carddav:3:p33-carddav-d756d7bbf-g7l9v:8080:2646B1416:9b4030e8d2d2; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=33; via=xrail:icloud-xrail-group101-ext-100pct-6d9f4cb6b5-vk77f:8301:26R423:grp101,631194250daa17e24277dea86cf30319:e310d67ecbd6e16e81654349c2957732:usrmr3; X-Apple-Request-UUID=28ff2023-f1e5-4be0-91f1-fa70ace4c948; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=72
Body:
<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">

	<response>
		<href>/.well-known/carddav/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

</multistatus>

HREFS: ['/.well-known/carddav/']
RESPONSE BLOCKS:
<response>
		<href>/.well-known/carddav/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

## 8 collections
PROPFIND https://p33-contacts.icloud.com:443/DSID-REDACTED/carddavhome/ auth=yes depth=1 ua=python-default
Status: 207 Location: 
Headers: Server=AppleHttpServer/382f421f086b; Date=Tue, 15 Dec 2026 04:20:57 GMT; Content-Type=application/xml; charset=UTF-8; Transfer-Encoding=chunked; Connection=close; X-Responding-Instance=carddav:3:p51-carddav-7b95cd6675-svft6:8080:2646B1416:9b4030e8d2d2; Strict-Transport-Security=max-age=31536000; includeSubDomains;; x-apple-user-partition=51; via=xrail:icloud-xrail-group115-ext-6b6bcd79d6-5x6bq:8301:26R423:grp115,631194250daa17e24277dea86cf30319:6c237b4fff4bed3daf6036d7448ee835:usrmr3; X-Apple-Request-UUID=47370d23-abd3-4ed7-b4ab-8392c4ffdb16; access-control-expose-headers=X-Apple-Request-UUID,Via; alt-svc=h3=":443"; ma=2592000; X-Apple-Edge-Response-Time=60
Body:
<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">

	<response>
		<href>/DSID-REDACTED/carddavhome/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

	<response>
		<href>/DSID-REDACTED/carddavhome/card/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>
<addressbook xmlns="urn:ietf:params:xml:ns:carddav"/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>

</multistatus>

HREFS: ['/DSID-REDACTED/carddavhome/', '/DSID-REDACTED/carddavhome/card/']
RESPONSE BLOCKS:
<response>
		<href>/DSID-REDACTED/carddavhome/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>
---
<response>
		<href>/DSID-REDACTED/carddavhome/card/</href>
		
		<propstat>
			<prop>
			
			
            
			
			
			
			
            
            
            
            
            

            
            
            
            
            
			
			
            
            
            
            
            
            
				<resourcetype>
					<collection/>
<addressbook xmlns="urn:ietf:params:xml:ns:carddav"/>

				</resourcetype>
			
            
            
            
            
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
             
			</prop>
			<status>HTTP/1.1 200 OK</status>
		</propstat>
		
		
		<propstat>
			<prop>
				<displayname/>

			</prop>
			<status>HTTP/1.1 404 Not Found</status>
		</propstat>
        
	</response>
