package bedrock

import (
	"encoding/json"

	sdk "github.com/andre-carbajal/naviserver-plugin-sdk"
)

func defaultDraftConfigJSON() string {
	props := Manifest().Types[0].Configuration.Properties
	defaults := make(map[string]any, len(props))
	for k, schema := range props {
		switch k {
		case keyServerPort, keyServerPortV6, keyServerUDPPorts, keyIncludeSnapshots:
			continue
		default:
			if schema.Default != nil {
				defaults[k] = schema.Default
			}
		}
	}
	encoded, err := json.Marshal(defaults)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

var CreationHTML = sdk.RenderCreateHTML(sdk.CreatePageSpec{
	Title: "Minecraft Bedrock setup",
	BodyHTML: `<form id="form"><label>Server name<input id="name" required minlength="3" maxlength="100"></label><label>Bedrock version<select id="version" required disabled></select></label>
<section><label class="toggle"><input id="snapshots" type="checkbox">Include previews (experimental)</label></section>
<div id="status" role="status">Waiting for NaviServer…</div></form>`,
	ScriptJS: `const el=id=>document.getElementById(id),B=window.NaviCreateBridge,defaultConfiguration=` + defaultDraftConfigJSON() + `;let generation=0,current=false,versions=[];
function setStatus(text){B.setStatus(el('status'),text);}
function draft(){const configuration={...defaultConfiguration,includeSnapshots:el('snapshots').checked};const version=el('version').value,valid=current&&versions.includes(version)&&el('form').checkValidity()&&el('name').value.trim().length>=3;B.draft(valid,{name:el('name').value.trim(),version,configuration});}
function transient(error){const message=String(error?.message||error).toLowerCase(),http=message.match(/(?:provider\s+)?http\s+(\d{3})/);if(http){const status=Number(http[1]);return status===408||status===425||status===429||status>=500;}if(/no compatible|unsupported|invalid|requires windows|requires ubuntu/.test(message))return false;return /timed out|timeout|temporar|unavailable|offline|network|fetch|connection|provider|extension operation failed|operation unavailable or not authorized/.test(message);}
async function refresh(){const ticket=++generation,previous=el('version').value;current=false;versions=[];el('version').disabled=true;B.choices(el('version'),[],previous);draft();setStatus('Loading Bedrock versions…');for(let attempt=0;attempt<3;attempt++){try{const data=await B.rpc('create.options',{includeSnapshots:el('snapshots').checked}),available=Array.isArray(data?.versions)?data.versions:[];if(ticket!==generation)return;versions=available;B.choices(el('version'),available,previous);current=available.includes(el('version').value);el('version').disabled=!available.length;setStatus(current?'':'No compatible Bedrock versions are currently offered.');draft();return;}catch(error){if(ticket!==generation)return;if(attempt<2&&transient(error)){setStatus(` + "`Bedrock version provider unavailable; retrying automatically (${attempt+1}/2)…`" + `);await new Promise(resolve=>setTimeout(resolve,attempt===0?500:1500));if(ticket!==generation)return;continue;}current=false;versions=[];B.choices(el('version'),[],previous);el('version').disabled=true;setStatus(error.message||'Unable to load Bedrock versions. Reload the page to try again.');draft();return;}}}
B.connect({form:el('form'),onReady:refresh});
el('form').addEventListener('submit',event=>event.preventDefault());el('form').addEventListener('input',draft);el('snapshots').addEventListener('change',refresh);el('version').addEventListener('change',draft);`,
})
